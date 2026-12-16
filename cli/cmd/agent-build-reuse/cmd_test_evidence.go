package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/cli"
	"github.com/cdsap/agent-build-reuse/cli/internal/gitid"
	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/testevidence"
)

func handleTestEvidence(args []string, workingDir, stateDir string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "Usage: agent-build-reuse test-evidence [capture|verify|export-init-script|export-apple-skip-args|export-go-skip-args] [options]")
		return 1
	}
	sub, rest := args[0], args[1:]
	repoID := cli.FlagValueOr(rest, "--repo", cli.RepoIDFromDir(workingDir))
	namespace := cli.FlagValueOr(rest, "--namespace", "default")
	taskPath := cli.FlagValueOr(rest, "--task", ":test")
	signingSecret := ""
	if sub == "capture" {
		signingSecret = cli.ResolveToken(rest, "--signing-private-key", "AGENT_BUILD_REUSE_SIGNING_PRIVATE_KEY")
	} else {
		signingSecret = cli.ResolveToken(rest, "--signing-public-key", "AGENT_BUILD_REUSE_SIGNING_PUBLIC_KEY")
	}
	if signingSecret == "" {
		signingSecret = cli.ResolveToken(rest, "--signing-secret", "AGENT_BUILD_REUSE_SIGNING_SECRET")
	}
	ctxFP := cli.FlagValue(rest, "--context")
	envFP := cli.FlagValue(rest, "--env")

	switch sub {
	case "capture":
		junitDirs := cli.FlagValues(rest, "--junit-dir")
		goJSONs := cli.FlagValues(rest, "--go-test-json")
		xcresultJSONs := cli.FlagValues(rest, "--xcresult-json")
		xcresultBundles := cli.FlagValues(rest, "--xcresult-bundle")
		if len(goJSONs) == 0 && len(junitDirs) == 0 && len(xcresultJSONs) == 0 && len(xcresultBundles) == 0 {
			fmt.Fprintln(stderr, "At least one --go-test-json <file>, --junit-dir <dir|file>, --xcresult-json <file>, or --xcresult-bundle <path.xcresult> is required")
			return 1
		}
		var minModTime time.Time
		if sinceStr := cli.FlagValue(rest, "--since-unix-ms"); sinceStr != "" {
			if ms, err := strconv.ParseInt(sinceStr, 10, 64); err == nil && ms > 0 {
				minModTime = time.UnixMilli(ms)
			}
		}
		seq := int64(1)
		if seqStr := cli.FlagValue(rest, "--sequence"); seqStr != "" {
			if v, err := strconv.ParseInt(seqStr, 10, 64); err == nil && v > 0 {
				seq = v
			}
		}
		outPath := cli.FlagValueOr(rest, "--out", filepath.Join(stateDir, "test-evidence.json"))
		nowStr := time.Now().UTC().Format(time.RFC3339)

		var classes []testevidence.ClassEvidence
		if len(goJSONs) > 0 {
			parsed, err := testevidence.ParseGoTestJSON(goJSONs, minModTime, seq, nowStr)
			if err != nil {
				fmt.Fprintln(stderr, "Failed parsing Go test JSON:", err)
				return 1
			}
			classes = append(classes, parsed...)
		}
		if len(junitDirs) > 0 {
			parsed, err := testevidence.ParseFreshJUnitXML(junitDirs, minModTime, seq, nowStr)
			if err != nil {
				fmt.Fprintln(stderr, "Failed parsing JUnit XML:", err)
				return 1
			}
			classes = append(classes, parsed...)
		}
		if len(xcresultJSONs) > 0 {
			parsed, err := testevidence.ParseXCResultJSON(xcresultJSONs, minModTime, seq, nowStr)
			if err != nil {
				fmt.Fprintln(stderr, "Failed parsing xcresult JSON:", err)
				return 1
			}
			classes = append(classes, parsed...)
		}
		for _, bundle := range xcresultBundles {
			parsed, err := testevidence.ParseXCResultBundle(bundle, minModTime, seq, nowStr)
			if err != nil {
				fmt.Fprintln(stderr, "Failed parsing xcresult bundle:", err)
				return 1
			}
			classes = append(classes, parsed...)
		}
		srcState, _ := gitid.NewWorkingTreeIdentity(workingDir).ComputeSourceState(nil)
		manifest := testevidence.Manifest{
			SchemaVersion:          model.SchemaVersionV1,
			RepositoryID:           repoID,
			Namespace:              namespace,
			TaskPath:               taskPath,
			SourceState:            srcState,
			ContextFingerprint:     ctxFP,
			EnvironmentFingerprint: envFP,
			CreatedAt:              nowStr,
			Tests:                  classes,
		}
		if cli.HasFlag(rest, "--merge") {
			if existingRaw, err := os.ReadFile(outPath); err == nil {
				if existing, err := model.DecodeVersioned[testevidence.Manifest](existingRaw, model.SchemaVersionV1); err == nil {
					manifest = testevidence.Merge(existing, manifest)
				}
			}
		}
		if err := manifest.Sign(signingSecret); err != nil {
			fmt.Fprintln(stderr, "Failed signing test evidence:", err)
			return 1
		}
		raw, err := model.CanonicalMarshal(manifest)
		if err != nil {
			fmt.Fprintln(stderr, "Failed marshaling test evidence:", err)
			return 1
		}
		if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
			fmt.Fprintln(stderr, "Failed creating output directory:", err)
			return 1
		}
		if err := os.WriteFile(outPath, raw, 0o644); err != nil {
			fmt.Fprintln(stderr, "Failed writing test evidence:", err)
			return 1
		}
		passed := 0
		for _, c := range manifest.Tests {
			if c.Status == testevidence.StatusPassed {
				passed++
			}
		}
		fmt.Fprintf(stdout, "Captured test evidence: task=%s classes=%d passed=%d signed=%v out=%s\n",
			taskPath, len(manifest.Tests), passed, manifest.Signature != "", outPath)
		return 0

	case "verify", "export-init-script", "export-apple-skip-args", "export-go-skip-args":
		inPath := cli.FlagValueOr(rest, "--in", filepath.Join(stateDir, "test-evidence.json"))
		raw, err := os.ReadFile(inPath)
		if err != nil {
			fmt.Fprintln(stderr, "Failed reading test evidence:", err)
			return 1
		}
		manifest, err := model.DecodeVersioned[testevidence.Manifest](raw, model.SchemaVersionV1)
		if err != nil {
			fmt.Fprintln(stderr, "Invalid test evidence manifest:", err)
			return 1
		}
		maxAge := 24 * time.Hour
		if hStr := cli.FlagValue(rest, "--max-age-hours"); hStr != "" {
			if h, err := strconv.Atoi(hStr); err == nil && h >= 0 {
				maxAge = time.Duration(h) * time.Hour
			}
		}
		var srcState model.SourceState
		if !cli.HasFlag(rest, "--skip-git-check") {
			srcState, _ = gitid.NewWorkingTreeIdentity(workingDir).ComputeSourceState(nil)
		}
		res := testevidence.Resolve(manifest, testevidence.ResolveOptions{
			RepositoryID:              repoID,
			Namespace:                 namespace,
			TaskPath:                  taskPath,
			SourceState:               srcState,
			ContextFingerprint:        ctxFP,
			EnvironmentFingerprint:    envFP,
			SigningSecret:             signingSecret,
			MaxAge:                    maxAge,
			AllowNestedClasses:        cli.HasFlag(rest, "--allow-nested"),
			ExplicitConsumerSelection: cli.HasFlag(rest, "--explicit-selection"),
			ForceRun:                  cli.HasFlag(rest, "--force-run"),
			DryRun:                    cli.HasFlag(rest, "--dry-run"),
		})
		if sub == "export-go-skip-args" {
			pkg := cli.FlagValue(rest, "--package")
			if pkg == "" {
				fmt.Fprintln(stderr, "--package <Go import path> is required; invoke go test for that package only")
				return 1
			}
			skipArgs := testevidence.RenderGoTestSkipArgs(res.ReusedClasses, pkg)
			content := strings.Join(skipArgs, "\n")
			if content != "" {
				content += "\n"
			}
			if out := cli.FlagValue(rest, "--out"); out != "" {
				if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
					fmt.Fprintln(stderr, err)
					return 1
				}
				if err := os.WriteFile(out, []byte(content), 0o644); err != nil {
					fmt.Fprintln(stderr, err)
					return 1
				}
			} else {
				fmt.Fprint(stdout, content)
			}
			return 0
		}
		if sub == "export-init-script" {
			outPath := cli.FlagValue(rest, "--out")
			if outPath == "" {
				fmt.Fprintln(stderr, "--out <init.gradle.kts> is required")
				return 1
			}
			script := testevidence.RenderGradleInitScript(taskPath, res.ReusedClasses)
			if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
				fmt.Fprintln(stderr, "Failed creating init script dir:", err)
				return 1
			}
			if err := os.WriteFile(outPath, []byte(script), 0o644); err != nil {
				fmt.Fprintln(stderr, "Failed writing init script:", err)
				return 1
			}
			fmt.Fprintf(stdout, "Exported Gradle init script: mode=%s skippedClasses=%d disableTaskCachePush=%v out=%s\n",
				res.Mode, len(res.ReusedClasses), res.DisableTaskCachePush, outPath)
			return 0
		}
		if sub == "export-apple-skip-args" {
			format := strings.ToLower(cli.FlagValueOr(rest, "--format", "xcodebuild"))
			var skipArgs []string
			switch format {
			case "xcodebuild", "xcode":
				skipArgs = testevidence.RenderXcodeSkipArgs(res.ReusedClasses)
			case "swift-test", "swiftpm", "swift":
				skipArgs = testevidence.RenderSwiftTestSkipArgs(res.ReusedClasses)
			default:
				fmt.Fprintf(stderr, "Unsupported --format %q (expected xcodebuild or swift-test)\n", format)
				return 1
			}
			if outPath := cli.FlagValue(rest, "--out"); outPath != "" {
				if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
					fmt.Fprintln(stderr, "Failed creating skip-args output dir:", err)
					return 1
				}
				content := strings.Join(skipArgs, "\n")
				if content != "" {
					content += "\n"
				}
				if err := os.WriteFile(outPath, []byte(content), 0o644); err != nil {
					fmt.Fprintln(stderr, "Failed writing skip-args file:", err)
					return 1
				}
				fmt.Fprintf(stdout, "Exported Apple skip args: format=%s mode=%s skippedSuites=%d out=%s\n",
					format, res.Mode, len(res.ReusedClasses), outPath)
				return 0
			}
			if len(skipArgs) > 0 {
				fmt.Fprintln(stdout, strings.Join(skipArgs, " "))
			}
			return 0
		}
		if cli.HasFlag(rest, "--json") {
			b, _ := json.MarshalIndent(res, "", "  ")
			fmt.Fprintln(stdout, string(b))
		} else {
			fmt.Fprintf(stdout, "Test evidence resolution: mode=%s reused=%d rejected=%d disableTaskCachePush=%v reason=%s\n",
				res.Mode, len(res.ReusedClasses), len(res.RejectedClasses), res.DisableTaskCachePush, res.GlobalRejectReason)
		}
		return 0

	default:
		fmt.Fprintf(stderr, "Unknown test-evidence subcommand: %s\n", sub)
		return 1
	}
}
