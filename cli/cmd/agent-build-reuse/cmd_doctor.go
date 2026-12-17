package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/cli"
	"github.com/cdsap/agent-build-reuse/cli/internal/gitid"
	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/onboarding"
)

type doctorReport struct {
	CLIVersion      string            `json:"cliVersion"`
	WorkingDir      string            `json:"workingDir"`
	RepositoryID    string            `json:"repositoryId"`
	BuildSystem     string            `json:"buildSystem"`
	DefaultTasks    string            `json:"defaultTasks"`
	OS              string            `json:"os"`
	Arch            string            `json:"arch"`
	GitHeadSHA      string            `json:"gitHeadSha,omitempty"`
	GitTreeSHA      string            `json:"gitTreeSha,omitempty"`
	GitDirty        bool              `json:"gitDirty"`
	SigningMode     string            `json:"signingMode"`
	RemoteURL       string            `json:"remoteUrl,omitempty"`
	RemoteStatus    string            `json:"remoteStatus"`
	Toolchains      map[string]string `json:"toolchains"`
	Recommendations []string          `json:"recommendations"`
}

func handleDoctor(args []string, workingDir, stateDir string, stdout, stderr io.Writer) int {
	info := onboarding.DetectProject(workingDir)
	repoID := cli.FlagValueOr(args, "--repo", info.RepositoryID)
	if repoID == "" {
		repoID = cli.RepoIDFromDir(workingDir)
	}
	remoteURL := strings.TrimSpace(cli.FlagValue(args, "--remote"))
	if remoteURL == "" {
		remoteURL = strings.TrimSpace(os.Getenv("ABR_SERVER_URL"))
	}

	buildSystem := info.BuildSystem
	defaultTasks := info.DefaultTasks
	if buildSystem == "gradle" && !info.HasWrapper {
		if _, err := os.Stat(filepath.Join(workingDir, "go.mod")); err == nil {
			buildSystem = "go"
			defaultTasks = "GOCACHE=$PWD/.gocache go test ./..."
		} else if _, err := os.Stat(filepath.Join(workingDir, "tsconfig.json")); err == nil {
			buildSystem = "node"
			defaultTasks = "npx tsc --incremental"
		} else if _, err := os.Stat(filepath.Join(workingDir, "package.json")); err == nil {
			buildSystem = "node"
			defaultTasks = "npm run build"
		}
	}

	rep := doctorReport{
		CLIVersion:      model.CLIVersion,
		WorkingDir:      workingDir,
		RepositoryID:    repoID,
		BuildSystem:     buildSystem,
		DefaultTasks:    defaultTasks,
		OS:              runtime.GOOS,
		Arch:            runtime.GOARCH,
		SigningMode:     detectSigningMode(args),
		RemoteURL:       remoteURL,
		Toolchains:      map[string]string{},
		Recommendations: []string{},
	}

	if srcState, err := gitid.NewWorkingTreeIdentity(workingDir).ComputeSourceState(nil); err == nil {
		if srcState.HeadCommitSHA != nil {
			rep.GitHeadSHA = *srcState.HeadCommitSHA
		}
		if srcState.GitTreeSHA != nil {
			rep.GitTreeSHA = *srcState.GitTreeSHA
		}
		rep.GitDirty = srcState.HasStagedChanges || srcState.HasUnstagedChanges
	} else {
		rep.Recommendations = append(rep.Recommendations, "Initialize or run inside a Git repository so checkpoints can bind to commit/tree SHAs.")
	}

	switch buildSystem {
	case "gradle":
		rep.Toolchains["gradle"] = info.GradleVersion
		rep.Toolchains["javaMajor"] = info.JavaMajor
	case "go":
		if gv := cli.DetectGoVersion(); gv != "" {
			rep.Toolchains["go"] = gv
		}
	case "node":
		if nv := cli.DetectNodeVersion(); nv != "" {
			rep.Toolchains["node"] = nv
		}
	case "xcode":
		if v, b := cli.DetectXcodeVersion(); v != "" {
			rep.Toolchains["xcode"] = fmt.Sprintf("%s (%s)", v, b)
		}
		if sv := cli.DetectSwiftVersion(); sv != "" {
			rep.Toolchains["swift"] = sv
		}
	case "swiftpm":
		if sv := cli.DetectSwiftVersion(); sv != "" {
			rep.Toolchains["swift"] = sv
		}
	case "rust":
		if rv := cli.DetectRustVersion(); rv != "" {
			rep.Toolchains["rustc"] = rv
		}
		if cv := cli.DetectCargoVersion(); cv != "" {
			rep.Toolchains["cargo"] = cv
		}
	case "ninja":
		if cm := cli.DetectCMakeVersion(); cm != "" {
			rep.Toolchains["cmake"] = cm
		}
		if nv := cli.DetectNinjaVersion(); nv != "" {
			rep.Toolchains["ninja"] = nv
		}
		if cc := cli.DetectCompilerVersion(); cc != "" {
			rep.Toolchains["compiler"] = cc
		}
	}

	rep.RemoteStatus = checkRemoteStatus(remoteURL, stateDir)
	if rep.SigningMode == "none" {
		rep.Recommendations = append(rep.Recommendations, "Run `agent-build-reuse keygen` to enable zero-secret Ed25519 manifest signing (fork-safe CI).")
	}
	if remoteURL == "" {
		rep.Recommendations = append(rep.Recommendations, "Pass `--remote gs://<bucket>/prefix`, `s3://<bucket>/prefix`, or your Cloud Run URL to share checkpoints with CI.")
	}
	if info.BuildSystem == "xcode" {
		rep.Recommendations = append(rep.Recommendations, "Pass `--include-compilation-cache` with `COMPILATION_CACHE_ENABLE_CACHING=YES` on Xcode 26+ for stacked llbuild + LLVM CAS reuse.")
	}

	if cli.HasFlag(args, "--json") {
		b, _ := json.MarshalIndent(rep, "", "  ")
		fmt.Fprintln(stdout, string(b))
		return 0
	}

	fmt.Fprintf(stdout, "agent-build-reuse doctor (%s, %s/%s)\n", rep.CLIVersion, rep.OS, rep.Arch)
	fmt.Fprintf(stdout, "  Repository:    %s\n", rep.RepositoryID)
	fmt.Fprintf(stdout, "  Build system:  %s (%s)\n", rep.BuildSystem, rep.DefaultTasks)
	if rep.GitHeadSHA != "" {
		dirty := "clean"
		if rep.GitDirty {
			dirty = "dirty"
		}
		fmt.Fprintf(stdout, "  Git HEAD:      %s (tree=%s, %s)\n", shortHex(rep.GitHeadSHA), shortHex(rep.GitTreeSHA), dirty)
	} else {
		fmt.Fprintf(stdout, "  Git HEAD:      not a git repository\n")
	}
	fmt.Fprintf(stdout, "  Signing mode:  %s\n", rep.SigningMode)
	fmt.Fprintf(stdout, "  Remote store:  %s\n", rep.RemoteStatus)
	if len(rep.Toolchains) > 0 {
		fmt.Fprintln(stdout, "  Toolchains:")
		for k, v := range rep.Toolchains {
			fmt.Fprintf(stdout, "    - %s: %s\n", k, v)
		}
	}
	if len(rep.Recommendations) > 0 {
		fmt.Fprintln(stdout, "  Recommendations:")
		for _, rec := range rep.Recommendations {
			fmt.Fprintf(stdout, "    * %s\n", rec)
		}
	}
	return 0
}

func detectSigningMode(args []string) string {
	priv := cli.ResolveToken(args, "--signing-private-key", "AGENT_BUILD_REUSE_SIGNING_PRIVATE_KEY")
	pub := cli.ResolveToken(args, "--signing-public-key", "AGENT_BUILD_REUSE_SIGNING_PUBLIC_KEY")
	sec := cli.ResolveToken(args, "--signing-secret", "AGENT_BUILD_REUSE_SIGNING_SECRET")
	if model.IsEd25519PrivateKey(priv) && model.IsEd25519PublicKey(pub) {
		return "ed25519 (producer + verifier)"
	}
	if model.IsEd25519PrivateKey(priv) {
		return "ed25519-priv (producer)"
	}
	if model.IsEd25519PublicKey(pub) {
		return "ed25519-pub (zero-secret verifier)"
	}
	if sec != "" {
		if model.IsEd25519Key(sec) {
			return "ed25519"
		}
		return "hmac-sha256"
	}
	return "none"
}

func checkRemoteStatus(remoteURL, stateDir string) string {
	if remoteURL == "" {
		storePath := filepath.Join(stateDir, "store")
		if _, err := os.Stat(storePath); err == nil {
			return fmt.Sprintf("local (%s, present)", storePath)
		}
		return fmt.Sprintf("local (%s, not initialized)", storePath)
	}
	lower := strings.ToLower(remoteURL)
	switch {
	case strings.HasPrefix(lower, "gs://"):
		return fmt.Sprintf("serverless GCS (%s)", remoteURL)
	case strings.HasPrefix(lower, "s3://"):
		return fmt.Sprintf("serverless S3 (%s)", remoteURL)
	case strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://"):
		healthURL := strings.TrimRight(remoteURL, "/") + "/healthz"
		client := &http.Client{Timeout: 3 * time.Second}
		resp, err := client.Get(healthURL)
		if err != nil {
			return fmt.Sprintf("http (%s, unreachable: %v)", remoteURL, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			return fmt.Sprintf("http (%s, healthy)", remoteURL)
		}
		return fmt.Sprintf("http (%s, status %d)", remoteURL, resp.StatusCode)
	default:
		return fmt.Sprintf("invalid URI (%s)", remoteURL)
	}
}

func shortHex(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}
