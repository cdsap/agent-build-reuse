package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/cli"
	"github.com/cdsap/agent-build-reuse/cli/internal/gitid"
	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/testevidence"
)

func handleTestEvidence(args []string, workingDir, stateDir string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "Usage: agent-build-reuse test-evidence [capture|verify|export-init-script] [options]")
		return 1
	}
	sub, rest := args[0], args[1:]
	repoID := cli.FlagValueOr(rest, "--repo", cli.RepoIDFromDir(workingDir))
	namespace := cli.FlagValueOr(rest, "--namespace", "default")
	taskPath := cli.FlagValueOr(rest, "--task", ":test")
	signingSecret := cli.ResolveToken(rest, "--signing-secret", "AGENT_BUILD_REUSE_SIGNING_SECRET")
	ctxFP := cli.FlagValue(rest, "--context")
	envFP := cli.FlagValue(rest, "--env")

	switch sub {
	case "capture":
		junitDirs := cli.FlagValues(rest, "--junit-dir")
		if len(junitDirs) == 0 {
			fmt.Fprintln(stderr, "At least one --junit-dir <dir> is required")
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

		classes, err := testevidence.ParseFreshJUnitXML(junitDirs, minModTime, seq, nowStr)
		if err != nil {
			fmt.Fprintln(stderr, "Failed parsing JUnit XML:", err)
			return 1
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

	case "verify", "export-init-script":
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
