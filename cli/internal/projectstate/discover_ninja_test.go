package projectstate

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

func TestDiscoverNinjaPathsAndCompatibility(t *testing.T) {
	ws := t.TempDir()
	buildDir := filepath.Join(ws, "build")
	if err := os.MkdirAll(buildDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := DiscoverNinjaPaths(ws, "build"); err == nil {
		t.Fatalf("expected error when build.ninja is missing")
	}
	if err := os.WriteFile(filepath.Join(buildDir, "build.ninja"), []byte("ninja_required_version = 1.5\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	paths, err := DiscoverNinjaPaths(ws, "")
	if err != nil || len(paths) != 1 || paths[0] != "build" {
		t.Fatalf("unexpected DiscoverNinjaPaths result: paths=%v err=%v", paths, err)
	}
	if _, err := DiscoverNinjaPaths(ws, "../outside"); err == nil {
		t.Fatalf("expected error for escaping relative path")
	}

	art := model.StateArtifact{
		SchemaVersion: model.SchemaVersionV1,
		Kind:          KindShardedOutputArchive,
		Profile:       ProfileOutputsOnly,
		LogicalPath:   "abr-shards/shard-000",
		Compatibility: model.CompatibilityRequirements{
			BuildSystem:     "ninja",
			CMakeVersion:    "3.31.6",
			NinjaVersion:    "1.12.1",
			CompilerVersion: "g++ 13.3.0",
			OSFamily:        "linux",
			OSArch:          "amd64",
		},
	}
	if reason := CheckArtifactCompatibility(art, art.Compatibility, "ws-digest", false); reason != "" {
		t.Fatalf("expected matching ninja compat, got %q", reason)
	}
	mismatch := art.Compatibility
	mismatch.CompilerVersion = "clang++ 18.1.3"
	if reason := CheckArtifactCompatibility(art, mismatch, "ws-digest", false); reason == "" {
		t.Fatalf("expected compiler mismatch to be rejected")
	}
}
