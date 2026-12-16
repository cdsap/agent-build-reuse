package projectstate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

func TestDiscoverRustPathsAndCompatibility(t *testing.T) {
	ws := t.TempDir()
	if _, err := DiscoverRustPaths(ws, "target"); err == nil {
		t.Fatalf("expected error when target/ is missing")
	}
	if _, err := DiscoverRustPaths(ws, "../escape"); err == nil {
		t.Fatalf("expected error for escaping target path")
	}
	if err := os.MkdirAll(filepath.Join(ws, "target", "debug", "deps"), 0o755); err != nil {
		t.Fatal(err)
	}
	paths, err := DiscoverRustPaths(ws, "")
	if err != nil {
		t.Fatalf("DiscoverRustPaths: %v", err)
	}
	if len(paths) != 1 || paths[0] != "target" {
		t.Fatalf("unexpected rust paths: %v", paths)
	}

	wsDigest := "sha256:ws"
	art := model.StateArtifact{
		Kind:        "OUTPUT_ARCHIVE",
		Profile:     ProfileOutputsOnly,
		LogicalPath: "target",
		Compatibility: model.CompatibilityRequirements{
			BuildSystem:               "rust",
			RustVersion:               "1.86.0",
			CargoVersion:              "1.86.0",
			RustTarget:                "x86_64-unknown-linux-gnu",
			OSFamily:                  "linux",
			OSArch:                    "amd64",
			RequiresSameWorkspacePath: true,
			WorkspacePathDigest:       &wsDigest,
		},
	}
	if reason := CheckArtifactCompatibility(art, art.Compatibility, wsDigest, false); reason != "" {
		t.Fatalf("expected compatible rust artifact, got %q", reason)
	}
	diffRust := art.Compatibility
	diffRust.RustVersion = "1.87.0"
	if reason := CheckArtifactCompatibility(art, diffRust, wsDigest, false); !strings.Contains(reason, "INCOMPATIBLE_RUST_VERSION") {
		t.Fatalf("expected INCOMPATIBLE_RUST_VERSION, got %q", reason)
	}
	diffTarget := art.Compatibility
	diffTarget.RustTarget = "aarch64-unknown-linux-gnu"
	if reason := CheckArtifactCompatibility(art, diffTarget, wsDigest, false); !strings.Contains(reason, "INCOMPATIBLE_RUST_TARGET") {
		t.Fatalf("expected INCOMPATIBLE_RUST_TARGET, got %q", reason)
	}

	// Ensure target/ subdirs containing src/ are allowed while .git and top-level src/ stay blocked.
	if isProtectedSourceRoot("target/debug/build/pcre2-sys-123/out/src/pcre2.c") {
		t.Fatalf("expected target/ output subdir with src/ to be allowed")
	}
	if !isProtectedSourceRoot("src/main.rs") {
		t.Fatalf("expected top-level src/ to stay blocked")
	}
	if !isExcludedFile("target/.cargo-lock", false, false) {
		t.Fatalf("expected .cargo-lock to be excluded")
	}
	if !shouldPreserveMtimes(CaptureRequest{Compatibility: model.CompatibilityRequirements{BuildSystem: "rust"}}) {
		t.Fatalf("expected rust captures to preserve mtimes automatically")
	}
}
