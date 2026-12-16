package onboarding

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/cdsap/agent-build-reuse/cli/internal/hooks"
)

const (
	BackendCloudRun = "cloudrun"
	BackendGCS      = "gcs"
	BackendS3       = "s3"

	agentGuideBegin = "<!-- agent-build-reuse:begin -->"
	agentGuideEnd   = "<!-- agent-build-reuse:end -->"
)

var gradleWrapperVersionRe = regexp.MustCompile(`gradle-([0-9]+\.[0-9]+(?:\.[0-9]+)?)-`)

// ProjectInfo holds auto-detected repository and build-system metadata.
type ProjectInfo struct {
	RepositoryID  string
	BuildSystem   string // gradle | xcode | swiftpm
	GradleVersion string
	HasWrapper    bool
	IsAndroid     bool
	DefaultTasks  string
	JavaMajor     string
}

// InitOptions configures `agent-build-reuse init`.
type InitOptions struct {
	WorkingDir      string
	RepositoryID    string
	Backend         string // cloudrun | gcs | s3
	RemoteURL       string
	CLIVersion      string
	JavaMajor       string
	Tasks           string
	CIWorkflowPath  string
	AgentGuidePath  string
	WriteCI         bool
	WriteAgentGuide bool
	InstallHooks    bool
	Force           bool
	DryRun          bool
}

// InitResult reports what `init` detected, generated, or skipped.
type InitResult struct {
	Detected       ProjectInfo
	Backend        string
	RemoteURL      string
	CIWorkflow     string
	AgentGuide     string
	WrittenFiles   []string
	SkippedFiles   []string
	InstalledHooks []string
	PlannedActions []string
}

// DetectProject inspects workingDir for Git origin, Gradle wrapper, Xcode projects, and SwiftPM.
func DetectProject(workingDir string) ProjectInfo {
	info := ProjectInfo{
		RepositoryID:  detectGitRepoID(workingDir),
		BuildSystem:   "gradle",
		GradleVersion: "9.7.1",
		DefaultTasks:  "assemble",
		JavaMajor:     "21",
	}
	if _, err := os.Stat(filepath.Join(workingDir, "gradlew")); err == nil {
		info.HasWrapper = true
	}
	propsPath := filepath.Join(workingDir, "gradle", "wrapper", "gradle-wrapper.properties")
	if b, err := os.ReadFile(propsPath); err == nil {
		if m := gradleWrapperVersionRe.FindSubmatch(b); len(m) == 2 {
			info.GradleVersion = string(m[1])
		}
	}
	if !info.HasWrapper {
		if entries, err := os.ReadDir(workingDir); err == nil {
			hasXcodeProj := false
			hasPackageSwift := false
			hasCargoToml := false
			hasCMakeLists := false
			for _, e := range entries {
				n := e.Name()
				if strings.HasSuffix(n, ".xcodeproj") || strings.HasSuffix(n, ".xcworkspace") {
					hasXcodeProj = true
				} else if n == "Package.swift" {
					hasPackageSwift = true
				} else if n == "Cargo.toml" {
					hasCargoToml = true
				} else if n == "CMakeLists.txt" || n == "build.ninja" {
					hasCMakeLists = true
				}
			}
			if hasXcodeProj {
				info.BuildSystem = "xcode"
				info.DefaultTasks = "xcodebuild -scheme App -destination 'platform=macOS' -derivedDataPath .abr-derived-data build"
				return info
			}
			if hasPackageSwift {
				info.BuildSystem = "swiftpm"
				info.DefaultTasks = "swift build"
				return info
			}
			if hasCargoToml {
				info.BuildSystem = "rust"
				info.DefaultTasks = "cargo build"
				return info
			}
			if hasCMakeLists {
				info.BuildSystem = "ninja"
				info.DefaultTasks = "cmake -B build -G Ninja && ninja -C build"
				return info
			}
		}
	}
	for _, candidate := range []string{
		filepath.Join(workingDir, "gradle", "libs.versions.toml"),
		filepath.Join(workingDir, "app", "build.gradle.kts"),
		filepath.Join(workingDir, "app", "build.gradle"),
		filepath.Join(workingDir, "settings.gradle.kts"),
	} {
		if b, err := os.ReadFile(candidate); err == nil {
			s := string(b)
			if strings.Contains(s, "com.android.application") || strings.Contains(s, "androidApplication") || strings.Contains(s, "com.android.library") {
				info.IsAndroid = true
				info.DefaultTasks = ":app:assembleDebug"
				break
			}
		}
	}
	return info
}

func detectGitRepoID(workingDir string) string {
	cmd := exec.Command("git", "remote", "get-url", "origin")
	cmd.Dir = workingDir
	if out, err := cmd.Output(); err == nil {
		if norm := NormalizeGitOrigin(string(out)); norm != "" {
			return norm
		}
	}
	base := filepath.Base(workingDir)
	if base == "" || base == "." || base == "/" {
		return "local/repo"
	}
	return base
}

// NormalizeGitOrigin turns git@github.com:org/repo.git or https://github.com/org/repo.git into org/repo.
func NormalizeGitOrigin(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimSuffix(s, ".git")
	if idx := strings.Index(s, "://"); idx >= 0 {
		s = s[idx+3:]
		if slash := strings.Index(s, "/"); slash >= 0 {
			s = s[slash+1:]
		}
	} else if colon := strings.Index(s, ":"); colon >= 0 {
		s = s[colon+1:]
	}
	return strings.Trim(s, "/")
}

// InferBackend resolves backend from explicit flag or --remote URI scheme.
func InferBackend(explicit, remoteURL string) string {
	switch strings.ToLower(strings.TrimSpace(explicit)) {
	case BackendCloudRun, BackendGCS, BackendS3:
		return strings.ToLower(strings.TrimSpace(explicit))
	}
	lower := strings.ToLower(strings.TrimSpace(remoteURL))
	switch {
	case strings.HasPrefix(lower, "gs://"):
		return BackendGCS
	case strings.HasPrefix(lower, "s3://"):
		return BackendS3
	default:
		return BackendCloudRun
	}
}

// Run executes `agent-build-reuse init` according to opts.
func Run(opts InitOptions) (InitResult, error) {
	detected := DetectProject(opts.WorkingDir)
	if opts.RepositoryID != "" {
		detected.RepositoryID = opts.RepositoryID
	}
	if opts.JavaMajor != "" {
		detected.JavaMajor = opts.JavaMajor
	}
	if opts.Tasks != "" {
		detected.DefaultTasks = opts.Tasks
	}
	backend := InferBackend(opts.Backend, opts.RemoteURL)
	remote := strings.TrimSpace(opts.RemoteURL)
	if remote == "" {
		switch backend {
		case BackendGCS:
			remote = "gs://your-abr-bucket/cache"
		case BackendS3:
			remote = "s3://your-abr-bucket/cache"
		default:
			remote = "${{ vars.ABR_SERVER_URL }}"
		}
	}
	cliVer := strings.TrimSpace(opts.CLIVersion)
	if cliVer == "" {
		cliVer = "v0.4.1"
	}

	ciPath := opts.CIWorkflowPath
	if ciPath == "" {
		ciPath = filepath.Join(opts.WorkingDir, ".github", "workflows", "abr-ci.yml")
	} else if !filepath.IsAbs(ciPath) {
		ciPath = filepath.Join(opts.WorkingDir, ciPath)
	}
	guidePath := opts.AgentGuidePath
	if guidePath == "" {
		guidePath = filepath.Join(opts.WorkingDir, "AGENTS.md")
	} else if !filepath.IsAbs(guidePath) {
		guidePath = filepath.Join(opts.WorkingDir, guidePath)
	}

	res := InitResult{
		Detected:   detected,
		Backend:    backend,
		RemoteURL:  remote,
		CIWorkflow: RenderCIWorkflow(detected, backend, remote, cliVer),
		AgentGuide: RenderAgentGuide(detected, backend, remote),
	}

	if opts.WriteCI {
		if opts.DryRun {
			res.PlannedActions = append(res.PlannedActions, "write "+ciPath)
		} else {
			if _, err := os.Stat(ciPath); err == nil && !opts.Force {
				res.SkippedFiles = append(res.SkippedFiles, ciPath+" (already exists; pass --force to overwrite)")
			} else {
				if err := os.MkdirAll(filepath.Dir(ciPath), 0o755); err != nil {
					return res, fmt.Errorf("create workflow dir: %w", err)
				}
				if err := os.WriteFile(ciPath, []byte(res.CIWorkflow), 0o644); err != nil {
					return res, fmt.Errorf("write workflow %s: %w", ciPath, err)
				}
				res.WrittenFiles = append(res.WrittenFiles, ciPath)
			}
		}
	}

	if opts.WriteAgentGuide {
		if opts.DryRun {
			res.PlannedActions = append(res.PlannedActions, "upsert "+guidePath)
		} else {
			if err := upsertDelimitedBlock(guidePath, res.AgentGuide); err != nil {
				return res, fmt.Errorf("update agent guide %s: %w", guidePath, err)
			}
			res.WrittenFiles = append(res.WrittenFiles, guidePath)
		}
	}

	if opts.InstallHooks {
		if opts.DryRun {
			res.PlannedActions = append(res.PlannedActions, "install git hooks (best-effort)")
		} else {
			installed, err := hooks.NewGitHooksManager(opts.WorkingDir, "agent-build-reuse").Install(nil)
			if err != nil {
				return res, fmt.Errorf("install git hooks: %w", err)
			}
			res.InstalledHooks = installed
		}
	}

	return res, nil
}

func upsertDelimitedBlock(path, block string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	existing, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return os.WriteFile(path, []byte(block+"\n"), 0o644)
		}
		return err
	}
	content := string(existing)
	start := strings.Index(content, agentGuideBegin)
	end := strings.Index(content, agentGuideEnd)
	if start >= 0 && end > start {
		updated := content[:start] + block + content[end+len(agentGuideEnd):]
		return os.WriteFile(path, []byte(updated), 0o644)
	}
	sep := "\n\n"
	if strings.HasSuffix(content, "\n\n") || content == "" {
		sep = ""
	} else if strings.HasSuffix(content, "\n") {
		sep = "\n"
	}
	return os.WriteFile(path, []byte(content+sep+block+"\n"), 0o644)
}

// RenderCIWorkflow emits a GitHub Actions workflow wired for the selected build system and backend.
func RenderCIWorkflow(info ProjectInfo, backend, remote, cliVersion string) string {
	if info.BuildSystem == "xcode" || info.BuildSystem == "swiftpm" {
		return renderAppleCIWorkflow(info, backend, remote, cliVersion)
	}
	if info.BuildSystem == "rust" {
		return renderRustCIWorkflow(info, backend, remote, cliVersion)
	}
	wsPath := "/tmp/abr-workspace/" + filepath.Base(info.RepositoryID)
	var authBlock, restoreCmd string

	switch backend {
	case BackendGCS:
		authBlock = `      - id: gcp-auth
        uses: google-github-actions/auth@v2
        with:
          workload_identity_provider: ${{ vars.GCP_WIF_PROVIDER }}
          service_account: ${{ vars.GCP_CI_READER_SA }}
          token_format: access_token`
		restoreCmd = fmt.Sprintf(`          GOOGLE_OAUTH_ACCESS_TOKEN="${{ steps.gcp-auth.outputs.access_token }}" \
          "$RUNNER_TEMP/agent-build-reuse" restore \
            --repo "${{ github.repository }}" \
            --commit "${{ github.sha }}" \
            --fallback-ancestors 5 \
            --profile incremental-experimental \
            --allow-experimental-history \
            --gradle-version "%s" \
            --java-major "%s" \
            --remote "%s" \
            --signing-secret "${{ secrets.ABR_SIGNING_SECRET }}"`, info.GradleVersion, info.JavaMajor, remote)

	case BackendS3:
		authBlock = `      - uses: aws-actions/configure-aws-credentials@v4
        with:
          role-to-assume: ${{ vars.AWS_ABR_READER_ROLE_ARN }}
          aws-region: ${{ vars.AWS_REGION || 'us-east-1' }}`
		restoreCmd = fmt.Sprintf(`          "$RUNNER_TEMP/agent-build-reuse" restore \
            --repo "${{ github.repository }}" \
            --commit "${{ github.sha }}" \
            --fallback-ancestors 5 \
            --profile incremental-experimental \
            --allow-experimental-history \
            --gradle-version "%s" \
            --java-major "%s" \
            --remote "%s" \
            --signing-secret "${{ secrets.ABR_SIGNING_SECRET }}"`, info.GradleVersion, info.JavaMajor, remote)

	default:
		authBlock = `      - name: Mint keyless GitHub Actions OIDC JWT
        id: oidc
        run: |
          JWT="$(curl -fsS -H "Authorization: bearer ${ACTIONS_ID_TOKEN_REQUEST_TOKEN}" \
            "${ACTIONS_ID_TOKEN_REQUEST_URL}&audience=agent-build-reuse" | python3 -c 'import json,sys; print(json.load(sys.stdin)["value"])')"
          echo "::add-mask::${JWT}"
          echo "jwt=${JWT}" >> "$GITHUB_OUTPUT"`
		restoreCmd = fmt.Sprintf(`          AGENT_BUILD_REUSE_CI_TOKEN="${{ steps.oidc.outputs.jwt }}" \
          "$RUNNER_TEMP/agent-build-reuse" restore \
            --repo "${{ github.repository }}" \
            --commit "${{ github.sha }}" \
            --fallback-ancestors 5 \
            --profile incremental-experimental \
            --allow-experimental-history \
            --gradle-version "%s" \
            --java-major "%s" \
            --remote "%s" \
            --signing-secret "${{ secrets.ABR_SIGNING_SECRET }}"`, info.GradleVersion, info.JavaMajor, remote)
	}

	return fmt.Sprintf(`# Generated by agent-build-reuse init (backend=%s)
name: CI (with agent-build-reuse)

on:
  pull_request:
  push:
    branches: [main]

permissions:
  contents: read
  id-token: write

jobs:
  build:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v7
        with:
          path: %s
          fetch-depth: 10
      - uses: actions/setup-java@v6
        with:
          distribution: temurin
          java-version: "%s"
      - uses: gradle/actions/setup-gradle@v6
        with:
          cache-read-only: true

      - name: Download verified static agent-build-reuse CLI (%s)
        run: |
          set -euo pipefail
          BASE="https://github.com/cdsap/agent-build-reuse/releases/download/%s"
          TMP="$(mktemp -d)"
          trap 'rm -rf "$TMP"' EXIT
          curl -fsSL "$BASE/agent-build-reuse-linux-amd64" -o "$TMP/agent-build-reuse-linux-amd64"
          curl -fsSL "$BASE/SHA256SUMS.txt" -o "$TMP/SHA256SUMS.txt"
          (cd "$TMP" && grep " agent-build-reuse-linux-amd64$" SHA256SUMS.txt | sha256sum -c -)
          chmod +x "$TMP/agent-build-reuse-linux-amd64"
          mv "$TMP/agent-build-reuse-linux-amd64" "$RUNNER_TEMP/agent-build-reuse"

%s

      - name: Restore verified coding-agent checkpoint (fail-open)
        working-directory: %s
        run: |
          set -euo pipefail
%s

      - name: Run Gradle build
        working-directory: %s
        run: ./gradlew %s --no-daemon
`, backend, wsPath, info.JavaMajor, cliVersion, cliVersion, authBlock, wsPath, restoreCmd, wsPath, info.DefaultTasks)
}

func renderAppleCIWorkflow(info ProjectInfo, backend, remote, cliVersion string) string {
	wsPath := "/tmp/abr-workspace/" + filepath.Base(info.RepositoryID)
	return fmt.Sprintf(`# Generated by agent-build-reuse init (buildSystem=%s, backend=%s)
name: macOS CI (with agent-build-reuse)

on:
  pull_request:
  push:
    branches: [main]

permissions:
  contents: read
  id-token: write

jobs:
  build:
    runs-on: macos-latest
    steps:
      - uses: actions/checkout@v7
        with:
          path: %s
          fetch-depth: 10

      - name: Download verified static agent-build-reuse CLI (%s)
        run: |
          set -euo pipefail
          BASE="https://github.com/cdsap/agent-build-reuse/releases/download/%s"
          TMP="$(mktemp -d)"
          trap 'rm -rf "$TMP"' EXIT
          curl -fsSL "$BASE/agent-build-reuse-darwin-arm64" -o "$TMP/agent-build-reuse-darwin-arm64"
          curl -fsSL "$BASE/SHA256SUMS.txt" -o "$TMP/SHA256SUMS.txt"
          (cd "$TMP" && grep " agent-build-reuse-darwin-arm64$" SHA256SUMS.txt | shasum -a 256 -c -)
          chmod +x "$TMP/agent-build-reuse-darwin-arm64"
          mv "$TMP/agent-build-reuse-darwin-arm64" "$RUNNER_TEMP/agent-build-reuse"

      - name: Restore verified coding-agent checkpoint & normalize Git mtimes (fail-open)
        working-directory: %s
        run: |
          set -euo pipefail
          "$RUNNER_TEMP/agent-build-reuse" restore \
            --repo "${{ github.repository }}" \
            --commit "${{ github.sha }}" \
            --fallback-ancestors 5 \
            --profile outputs-only \
            --build-system %s \
            --normalize-git-mtimes \
            --remote "%s" \
            --signing-secret "${{ secrets.ABR_SIGNING_SECRET }}"

      - name: Build (%s)
        working-directory: %s
        run: %s
`, info.BuildSystem, backend, wsPath, cliVersion, cliVersion, wsPath, info.BuildSystem, remote, info.BuildSystem, wsPath, info.DefaultTasks)
}

func renderRustCIWorkflow(info ProjectInfo, backend, remote, cliVersion string) string {
	wsPath := "/tmp/abr-workspace/" + filepath.Base(info.RepositoryID)
	return fmt.Sprintf(`# Generated by agent-build-reuse init (buildSystem=rust, backend=%s)
name: Rust CI (with agent-build-reuse)

on:
  pull_request:
  push:
    branches: [main]

permissions:
  contents: read
  id-token: write

jobs:
  build:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v7
        with:
          path: %s
          fetch-depth: 10

      - name: Download verified static agent-build-reuse CLI (%s)
        run: |
          set -euo pipefail
          BASE="https://github.com/cdsap/agent-build-reuse/releases/download/%s"
          TMP="$(mktemp -d)"
          trap 'rm -rf "$TMP"' EXIT
          curl -fsSL "$BASE/agent-build-reuse-linux-amd64" -o "$TMP/agent-build-reuse-linux-amd64"
          curl -fsSL "$BASE/SHA256SUMS.txt" -o "$TMP/SHA256SUMS.txt"
          (cd "$TMP" && grep " agent-build-reuse-linux-amd64$" SHA256SUMS.txt | sha256sum -c -)
          chmod +x "$TMP/agent-build-reuse-linux-amd64"
          mv "$TMP/agent-build-reuse-linux-amd64" "$RUNNER_TEMP/agent-build-reuse"

      - name: Restore verified coding-agent Cargo checkpoint & normalize Git mtimes (fail-open)
        working-directory: %s
        run: |
          set -euo pipefail
          "$RUNNER_TEMP/agent-build-reuse" restore \
            --repo "${{ github.repository }}" \
            --commit "${{ github.sha }}" \
            --fallback-ancestors 5 \
            --profile outputs-only \
            --build-system rust \
            --normalize-git-mtimes \
            --remote "%s" \
            --signing-secret "${{ secrets.ABR_SIGNING_SECRET }}"

      - name: Build (cargo)
        working-directory: %s
        run: %s
`, backend, wsPath, cliVersion, cliVersion, wsPath, remote, wsPath, info.DefaultTasks)
}

// RenderAgentGuide returns an idempotent Markdown block for AGENTS.md / CLAUDE.md.
func RenderAgentGuide(info ProjectInfo, backend, remote string) string {
	wsPath := "/tmp/abr-workspace/" + filepath.Base(info.RepositoryID)
	if info.BuildSystem == "xcode" || info.BuildSystem == "swiftpm" {
		discoverFlag := "--auto-discover-swiftpm"
		if info.BuildSystem == "xcode" {
			discoverFlag = "--auto-discover-xcode --derived-data-path .abr-derived-data"
		}
		return fmt.Sprintf(`%s
## Agent Build Reuse (%s CI Acceleration)

After finishing a green %s build in `+"`%s`"+`, publish a signed checkpoint so macOS CI skips recompilation:

`+"```bash"+`
# Workspace path matched with CI (%s)
%s
git commit -m "Implement change"
agent-build-reuse project-state capture \
  --repo %s \
  --profile outputs-only \
  %s \
  --normalize-git-mtimes \
  --preserve-mtimes \
  --bundle-shards 8 \
  --remote "%s" \
  --publish-checkpoint \
  --bind-commit HEAD
`+"```"+`

- Backend: `+"`%s`"+` (fail-open on CI).
%s`, agentGuideBegin, info.BuildSystem, info.BuildSystem, info.RepositoryID, wsPath, info.DefaultTasks, info.RepositoryID, discoverFlag, remote, backend, agentGuideEnd)
	}
	if info.BuildSystem == "rust" {
		return fmt.Sprintf(`%s
## Agent Build Reuse (Rust / Cargo CI Acceleration)

After finishing a green Cargo build in `+"`%s`"+`, publish a signed checkpoint so CI skips crate & proc-macro recompilation:

`+"```bash"+`
# Workspace path matched with CI (%s)
agent-build-reuse rust normalize-mtimes
%s
git commit -m "Implement change"
agent-build-reuse project-state capture \
  --repo %s \
  --profile outputs-only \
  --auto-discover-rust \
  --bundle-shards 16 \
  --remote "%s" \
  --publish-checkpoint \
  --bind-commit HEAD
`+"```"+`

- Backend: `+"`%s`"+` (fail-open on CI).
%s`, agentGuideBegin, info.RepositoryID, wsPath, info.DefaultTasks, info.RepositoryID, remote, backend, agentGuideEnd)
	}
	return fmt.Sprintf(`%s
## Agent Build Reuse (Gradle CI Acceleration)

After finishing a green Gradle verification build in this repository (`+"`%s`"+`), publish a signed checkpoint so GitHub Actions skips already-built tasks as `+"`UP-TO-DATE`"+`:

`+"```bash"+`
# Workspace path matched with CI (%s)
./gradlew %s
git commit -m "Implement change"
agent-build-reuse project-state capture \
  --repo %s \
  --profile incremental-experimental \
  --quiesce \
  --auto-discover-gradle \
  --bundle-shards 16 \
  --gradle-version %s \
  --java-major %s \
  --remote "%s" \
  --publish-checkpoint \
  --bind-commit HEAD
`+"```"+`

- Backend: `+"`%s`"+` (fail-open on CI; never blocks merges if unavailable).
%s`, agentGuideBegin, info.RepositoryID, wsPath, info.DefaultTasks, info.RepositoryID, info.GradleVersion, info.JavaMajor, remote, backend, agentGuideEnd)
}
