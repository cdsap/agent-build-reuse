package onboarding

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDetectProjectAndNormalizeOrigin(t *testing.T) {
	if got := NormalizeGitOrigin("git@github.com:cdsap/agent-build-reuse.git\n"); got != "cdsap/agent-build-reuse" {
		t.Fatalf("SSH origin normalize failed: %q", got)
	}
	if got := NormalizeGitOrigin("https://github.com/android/nowinandroid.git"); got != "android/nowinandroid" {
		t.Fatalf("HTTPS origin normalize failed: %q", got)
	}

	ws := t.TempDir()
	_ = os.MkdirAll(filepath.Join(ws, "gradle", "wrapper"), 0o755)
	_ = os.WriteFile(filepath.Join(ws, "gradlew"), []byte("#!/bin/sh\n"), 0o755)
	_ = os.WriteFile(filepath.Join(ws, "gradle", "wrapper", "gradle-wrapper.properties"),
		[]byte("distributionUrl=https\\://services.gradle.org/distributions/gradle-9.4.1-bin.zip\n"), 0o644)
	_ = os.WriteFile(filepath.Join(ws, "gradle", "libs.versions.toml"),
		[]byte("[plugins]\nandroid-application = { id = \"com.android.application\" }\n"), 0o644)

	info := DetectProject(ws)
	if !info.HasWrapper || info.GradleVersion != "9.4.1" || !info.IsAndroid || info.DefaultTasks != ":app:assembleDebug" {
		t.Fatalf("unexpected DetectProject: %+v", info)
	}
}

func TestRunInitDryRunWriteAndIdempotentUpsert(t *testing.T) {
	ws := t.TempDir()

	// 1. Dry-run writes nothing
	dryRes, err := Run(InitOptions{
		WorkingDir:      ws,
		RepositoryID:    "org/demo",
		RemoteURL:       "gs://my-bucket/abr",
		WriteCI:         true,
		WriteAgentGuide: true,
		DryRun:          true,
	})
	if err != nil {
		t.Fatalf("dry Run: %v", err)
	}
	if dryRes.Backend != BackendGCS || len(dryRes.WrittenFiles) != 0 || len(dryRes.PlannedActions) != 2 {
		t.Fatalf("unexpected dry-run result: %+v", dryRes)
	}
	if !strings.Contains(dryRes.CIWorkflow, "google-github-actions/auth@v2") {
		t.Fatalf("expected GCS WIF auth in workflow:\n%s", dryRes.CIWorkflow)
	}

	// 2. Write CI + AGENTS.md (preserving existing AGENTS.md content)
	agentsPath := filepath.Join(ws, "AGENTS.md")
	_ = os.WriteFile(agentsPath, []byte("# Existing Instructions\n\nKeep me.\n"), 0o644)

	res, err := Run(InitOptions{
		WorkingDir:      ws,
		RepositoryID:    "org/demo",
		RemoteURL:       "s3://aws-bucket/prefix",
		WriteCI:         true,
		WriteAgentGuide: true,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Backend != BackendS3 || len(res.WrittenFiles) != 2 {
		t.Fatalf("unexpected Run result: %+v", res)
	}
	if !strings.Contains(res.CIWorkflow, "aws-actions/configure-aws-credentials@v4") {
		t.Fatalf("expected AWS credentials action:\n%s", res.CIWorkflow)
	}

	// 3. Re-running without --force skips existing workflow and updates AGENTS.md idempotently
	res2, err := Run(InitOptions{
		WorkingDir:      ws,
		RepositoryID:    "org/demo",
		RemoteURL:       "https://abr.example.com",
		WriteCI:         true,
		WriteAgentGuide: true,
	})
	if err != nil {
		t.Fatalf("Run 2: %v", err)
	}
	if len(res2.SkippedFiles) != 1 {
		t.Fatalf("expected workflow skip without --force, got %+v", res2.SkippedFiles)
	}
	agentsBytes, _ := os.ReadFile(agentsPath)
	agentsStr := string(agentsBytes)
	if !strings.Contains(agentsStr, "Keep me.") || strings.Count(agentsStr, agentGuideBegin) != 1 || !strings.Contains(agentsStr, "https://abr.example.com") {
		t.Fatalf("AGENTS.md upsert not idempotent:\n%s", agentsStr)
	}
}

func TestDetectXcodeAndSwiftPMProjects(t *testing.T) {
	spmDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(spmDir, "Package.swift"), []byte("// swift-tools-version: 5.9\n"), 0o644)
	spmInfo := DetectProject(spmDir)
	if spmInfo.BuildSystem != "swiftpm" || spmInfo.DefaultTasks != "swift build" {
		t.Fatalf("expected swiftpm detection, got %+v", spmInfo)
	}
	res, err := Run(InitOptions{WorkingDir: spmDir, RepositoryID: "acme/swift-kit", RemoteURL: "gs://bucket", DryRun: true, WriteCI: true, WriteAgentGuide: true})
	if err != nil {
		t.Fatalf("swiftpm init: %v", err)
	}
	if !strings.Contains(res.CIWorkflow, "runs-on: macos-latest") || !strings.Contains(res.CIWorkflow, "agent-build-reuse-darwin-arm64") || !strings.Contains(res.CIWorkflow, "--normalize-git-mtimes") {
		t.Fatalf("unexpected swiftpm CI workflow:\n%s", res.CIWorkflow)
	}

	xcDir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(xcDir, "MyApp.xcodeproj"), 0o755)
	xcInfo := DetectProject(xcDir)
	if xcInfo.BuildSystem != "xcode" || !strings.Contains(xcInfo.DefaultTasks, "xcodebuild") {
		t.Fatalf("expected xcode detection, got %+v", xcInfo)
	}

	rustDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(rustDir, "Cargo.toml"), []byte("[package]\nname = \"demo\"\nversion = \"0.1.0\"\n"), 0o644)
	rustInfo := DetectProject(rustDir)
	if rustInfo.BuildSystem != "rust" || rustInfo.DefaultTasks != "cargo build" {
		t.Fatalf("expected rust detection, got %+v", rustInfo)
	}
	rustRes, err := Run(InitOptions{WorkingDir: rustDir, RepositoryID: "acme/rust-cli", RemoteURL: "s3://bucket", DryRun: true, WriteCI: true, WriteAgentGuide: true})
	if err != nil {
		t.Fatalf("rust init: %v", err)
	}
	if !strings.Contains(rustRes.CIWorkflow, "--build-system rust") || !strings.Contains(rustRes.AgentGuide, "--auto-discover-rust") {
		t.Fatalf("unexpected rust init output:\n%s\n%s", rustRes.CIWorkflow, rustRes.AgentGuide)
	}
}
