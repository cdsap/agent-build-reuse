package projectstate

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestWindowsSymlinkTargetsRejected(t *testing.T) {
	for _, target := range []string{"C:relative", "C:/Windows", "//server/share", `\\server\share`, `..\escape`} {
		if reason := ValidateSafeRelativeSymlink("build", "build/link", target); reason == "" {
			t.Errorf("accepted Windows target %q", target)
		}
	}
}

func TestCopyRecursivePreservesSymlink(t *testing.T) {
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "data"), []byte("payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("data", filepath.Join(src, "link")); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "copy")
	if err := copyRecursive(src, dst); err != nil {
		t.Fatal(err)
	}
	target, err := os.Readlink(filepath.Join(dst, "link"))
	if err != nil || target != "data" {
		t.Fatalf("symlink lost: target=%q err=%v", target, err)
	}
}

func TestWindowsUnsafeLogicalPaths(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows filesystem rules")
	}
	for _, lp := range []string{"build/file:stream", "build/NUL", "build/COM1.txt", "build/trailing.", "build/trailing ", "build/a?b"} {
		t.Run(lp, func(t *testing.T) {
			_, _, _, _, reason := validateCaptureRoot(t.TempDir(), lp, ProfileOutputsOnly, CaptureRequest{})
			if reason != "INVALID_LOGICAL_PATH" {
				t.Fatalf("unsafe path %q: %q", lp, reason)
			}
		})
	}
	for _, lp := range []string{"SRC/output", ".GIT/config", "app/SRC/output", "build/SECRET.KEY"} {
		if !isProtectedSourceRoot(lp) {
			t.Errorf("unprotected Windows path %q", lp)
		}
	}
	if !hasOverlappingRoots([]string{"app/build", "APP/BUILD/classes"}) {
		t.Fatal("case aliases must serialize installs")
	}
}

func TestIsUnsafeWindowsSegment(t *testing.T) {
	for _, seg := range []string{"file:stream", "NUL", "nul.tar.gz", "COM1.txt", "com9 .log", "LPT1", "CON", "PRN", "AUX", "trailing.", "trailing ", "a?b", "bad\x01char"} {
		if !isUnsafeWindowsSegment(seg) {
			t.Errorf("expected unsafe Windows segment %q", seg)
		}
	}
	for _, seg := range []string{"build", "classes", "COM10.txt", "console.txt", "null.txt", ".gradle"} {
		if isUnsafeWindowsSegment(seg) {
			t.Errorf("expected safe Windows segment %q", seg)
		}
	}
}

func TestIsSubPathAllowsDotDotPrefix(t *testing.T) {
	base := t.TempDir()
	if !isSubPath(base, filepath.Join(base, "..cache")) {
		t.Fatal("ordinary dot-dot prefix rejected")
	}
	if isSubPath(base, filepath.Dir(base)) {
		t.Fatal("parent accepted")
	}
}

func TestSymlinkParentCannotRedirectCaptureOrInstall(t *testing.T) {
	ws, outside := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(outside, "build"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(ws, "module")); err != nil {
		t.Fatal(err)
	}
	_, _, _, _, reason := validateCaptureRoot(ws, "module/build", ProfileOutputsOnly, CaptureRequest{})
	if reason != "SYMLINK_PARENT_REJECTED" {
		t.Fatalf("capture followed parent link: %q", reason)
	}
	staging := t.TempDir()
	if err := os.MkdirAll(filepath.Join(staging, "module", "build"), 0o755); err != nil {
		t.Fatal(err)
	}
	if reason := installStagedRootTransactionally(ws, staging, "module/build", filepath.Join(ws, "module", "build")); reason != "SYMLINK_PARENT_REJECTED" {
		t.Fatalf("install followed parent link: %q", reason)
	}
}
