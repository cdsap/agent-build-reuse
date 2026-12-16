package projectstate

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

func TestCopyRecursiveAndDetectDotGradleVersionDir(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src-tree")
	if err := os.MkdirAll(filepath.Join(src, "nested", "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "root.txt"), []byte("root"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "nested", "dir", "leaf.bin"), []byte("leaf-bytes"), 0o755); err != nil {
		t.Fatal(err)
	}

	dst := filepath.Join(tmp, "dst-tree")
	if err := copyRecursive(src, dst); err != nil {
		t.Fatalf("copyRecursive failed: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dst, "nested", "dir", "leaf.bin"))
	if err != nil || string(got) != "leaf-bytes" {
		t.Fatalf("copyRecursive leaf mismatch: %q err=%v", string(got), err)
	}
	if err := copyRecursive(filepath.Join(tmp, "does-not-exist"), filepath.Join(tmp, "x")); err == nil {
		t.Fatal("expected error copying missing path")
	}

	// detectDotGradleVersionDir
	dotGradle := filepath.Join(tmp, ".gradle")
	if v := detectDotGradleVersionDir(dotGradle); v != "" {
		t.Fatalf("expected empty version for missing dir, got %q", v)
	}
	_ = os.MkdirAll(filepath.Join(dotGradle, "buildOutputCleanup"), 0o755)
	_ = os.MkdirAll(filepath.Join(dotGradle, "8.14"), 0o755)
	_ = os.MkdirAll(filepath.Join(dotGradle, "9.7.1"), 0o755)
	if v := detectDotGradleVersionDir(dotGradle); v != "9.7.1" {
		t.Fatalf("expected latest semver 9.7.1, got %q", v)
	}
}

func TestQuiesceGradleDaemonsWithFakeWrapper(t *testing.T) {
	ws := filepath.Join(t.TempDir(), "workspace with spaces")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	// No gradlew -> graceful no-op
	if QuiesceGradleDaemons(ws) {
		t.Fatal("expected false when no gradlew exists")
	}

	// Executable fake gradlew recording args
	marker := filepath.Join(ws, "stopped.txt")
	script := "#!/bin/sh\necho \"$@\" > \"" + marker + "\"\nexit 0\n"
	wrapper := "gradlew"
	if runtime.GOOS == "windows" {
		wrapper = "gradlew.bat"
		script = "@echo off\r\necho %* > \"" + marker + "\"\r\n"
	}
	if err := os.WriteFile(filepath.Join(ws, wrapper), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if !QuiesceGradleDaemons(ws) {
		t.Fatal("expected true with fake gradlew")
	}
	args, err := os.ReadFile(marker)
	if err != nil || strings.TrimSpace(string(args)) != "--stop" {
		t.Fatalf("expected --stop invocation, got %q err=%v", string(args), err)
	}
}

func TestNormalizePathPrefixAndFilterArtifacts(t *testing.T) {
	if got := NormalizePathPrefix(" :feature:settings:impl "); got != "feature/settings/impl" {
		t.Fatalf("NormalizePathPrefix mismatch: %q", got)
	}
	if got := NormalizePathPrefix("core\\model\\build\\"); got != "core/model/build" {
		t.Fatalf("NormalizePathPrefix backslash mismatch: %q", got)
	}

	arts := []model.StateArtifact{
		{LogicalPath: "app/build"},
		{LogicalPath: "core/model/build"},
		{LogicalPath: ".gradle/9.7.1/executionHistory"},
	}
	matched, filtered := FilterArtifactsByPrefixes(arts, []string{":core:model"}, true)
	if len(matched) != 2 || filtered["app/build"] != "FILTERED_OUT_BY_PATH_PREFIX" {
		t.Fatalf("unexpected filter result: matched=%+v filtered=%+v", matched, filtered)
	}
}
