package projectstate

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

func TestDiscoverGoPathsSafety(t *testing.T) {
	ws := t.TempDir()
	t.Setenv("GOCACHE", filepath.Join(ws, ".gocache"))
	if _, err := DiscoverGoPaths(ws, ""); err == nil {
		t.Fatal("missing cache accepted")
	}
	if err := os.MkdirAll(filepath.Join(ws, ".gocache"), 0o755); err != nil {
		t.Fatal(err)
	}
	paths, err := DiscoverGoPaths(ws, "")
	if err != nil || !reflect.DeepEqual(paths, []string{".gocache"}) {
		t.Fatalf("paths=%v err=%v", paths, err)
	}
	for _, dir := range []string{".git", "src"} {
		if err := os.MkdirAll(filepath.Join(ws, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{".", "../escape", filepath.Dir(ws), ".git", "src"} {
		if _, err := DiscoverGoPaths(ws, path); err == nil {
			t.Fatalf("unsafe path accepted: %s", path)
		}
	}
	if err := os.Symlink(filepath.Join(ws, ".gocache"), filepath.Join(ws, "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := DiscoverGoPaths(ws, "link"); err == nil {
		t.Fatal("symlink accepted")
	}
}

func TestDiscoverNodePaths(t *testing.T) {
	ws := t.TempDir()
	for _, dir := range []string{"dist/src", ".next/cache", ".next/server", ".turbo", "packages/app/dist", "node_modules/pkg/dist", ".git/dist", ".agent-build-reuse/dist", "src/dist"} {
		if err := os.MkdirAll(filepath.Join(ws, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"tsconfig.tsbuildinfo", "packages/app/app.tsbuildinfo", "node_modules/pkg/dep.tsbuildinfo", "src/source.ts"} {
		if err := os.WriteFile(filepath.Join(ws, name), []byte("data"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(ws, "dist"), filepath.Join(ws, "linked")); err != nil {
		t.Fatal(err)
	}
	paths, err := DiscoverNodePaths(ws)
	want := []string{".next/cache", ".turbo", "dist", "packages/app/app.tsbuildinfo", "packages/app/dist", "tsconfig.tsbuildinfo"}
	if err != nil || !reflect.DeepEqual(paths, want) {
		t.Fatalf("paths=%v err=%v", paths, err)
	}
}

func TestGoNodeCaptureRestoreAndCompatibility(t *testing.T) {
	for _, bs := range []string{"go", "node"} {
		t.Run(bs, func(t *testing.T) {
			ws := t.TempDir()
			roots := []string{".gocache"}
			files := []string{".gocache/00/hash-d"}
			if bs == "node" {
				roots = []string{"dist", ".next/cache", ".turbo", "tsconfig.tsbuildinfo"}
				files = []string{"dist/src/app.js", ".next/cache/data", ".turbo/data", "tsconfig.tsbuildinfo"}
			}
			for _, file := range files {
				p := filepath.Join(ws, file)
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte("cached output"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			compat := model.CompatibilityRequirements{BuildSystem: bs, GoVersion: "go1.24.0", NodeVersion: "v22.0.0"}
			req := CaptureRequest{WorkspaceDir: ws, Profile: ProfileOutputsOnly, Compatibility: compat, AllowedLogicalPaths: roots}
			if !shouldPreserveMtimes(req) {
				t.Fatal("mtimes not preserved")
			}
			adapter := NewArchiveProjectStateAdapter(store.NewLocalFileStore(t.TempDir()))
			captured, err := adapter.Capture(req)
			if err != nil || len(captured.Artifacts) != len(roots) {
				t.Fatalf("capture=%+v err=%v", captured, err)
			}
			dst := t.TempDir()
			restored := adapter.Restore(RestoreRequest{WorkspaceDir: dst, Artifacts: captured.Artifacts, CurrentCompatibility: compat})
			if len(restored.RestoredArtifacts) != len(roots) {
				t.Fatalf("restore=%+v", restored)
			}
			for _, file := range files {
				b, err := os.ReadFile(filepath.Join(dst, file))
				if err != nil || string(b) != "cached output" {
					t.Fatalf("%s: %q %v", file, b, err)
				}
			}
			different := compat
			different.GoVersion = "go1.25.0"
			different.NodeVersion = "v24.0.0"
			reason := CheckArtifactCompatibility(captured.Artifacts[0], different, "", false)
			if !strings.Contains(reason, "VERSION") {
				t.Fatalf("version mismatch accepted: %q", reason)
			}
			different = compat
			different.GradleVersion = "irrelevant"
			different.JavaMajorVersion = "irrelevant"
			if reason := CheckArtifactCompatibility(captured.Artifacts[0], different, "", false); reason != "" {
				t.Fatal(reason)
			}
		})
	}
}
