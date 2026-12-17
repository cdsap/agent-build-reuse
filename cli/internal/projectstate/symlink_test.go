package projectstate

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

func TestSafeRelativeSymlinksInDynamicFrameworkAcrossAllTransports(t *testing.T) {
	srcWS := t.TempDir()
	fwRoot := filepath.Join(srcWS, ".abr-derived-data", "Build", "Products", "Debug", "MyLib.framework")
	verA := filepath.Join(fwRoot, "Versions", "A")
	if err := os.MkdirAll(verA, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(verA, "MyLib"), []byte("MACHO-DYLIB"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Standard Apple .framework relative symlinks
	if err := os.Symlink("A", filepath.Join(fwRoot, "Versions", "Current")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("Versions/Current/MyLib", filepath.Join(fwRoot, "MyLib")); err != nil {
		t.Fatal(err)
	}
	// Unsafe absolute & escaping symlinks inside capture root MUST be skipped during capture
	_ = os.Symlink("/etc/passwd", filepath.Join(fwRoot, "BadAbs"))
	_ = os.Symlink("../../../../../../etc/passwd", filepath.Join(fwRoot, "BadEscape"))

	compat := model.CompatibilityRequirements{
		BuildSystem:  "xcode",
		XcodeVersion: "16.2",
		OSFamily:     "mac",
		OSArch:       "aarch64",
	}
	req := CaptureRequest{
		WorkspaceDir:        srcWS,
		Profile:             ProfileOutputsOnly,
		Compatibility:       compat,
		AllowedLogicalPaths: []string{".abr-derived-data/Build/Products"},
		PreserveMtimes:      true,
	}

	verifyRestored := func(t *testing.T, mode, dstWS string) {
		t.Helper()
		dstFW := filepath.Join(dstWS, ".abr-derived-data", "Build", "Products", "Debug", "MyLib.framework")
		gotCur, err := os.Readlink(filepath.Join(dstFW, "Versions", "Current"))
		if err != nil || gotCur != "A" {
			t.Fatalf("%s: expected Versions/Current -> A, got %q err=%v", mode, gotCur, err)
		}
		gotBinLink, err := os.Readlink(filepath.Join(dstFW, "MyLib"))
		if err != nil || filepath.ToSlash(gotBinLink) != "Versions/Current/MyLib" {
			t.Fatalf("%s: expected MyLib -> Versions/Current/MyLib, got %q err=%v", mode, gotBinLink, err)
		}
		// Reading through the chained symlinks must yield the dylib bytes!
		data, err := os.ReadFile(filepath.Join(dstFW, "MyLib"))
		if err != nil || string(data) != "MACHO-DYLIB" {
			t.Fatalf("%s: reading through framework symlink failed: err=%v data=%q", mode, err, string(data))
		}
		if _, err := os.Lstat(filepath.Join(dstFW, "BadAbs")); !os.IsNotExist(err) {
			t.Fatalf("%s: expected BadAbs symlink NOT captured", mode)
		}
		if _, err := os.Lstat(filepath.Join(dstFW, "BadEscape")); !os.IsNotExist(err) {
			t.Fatalf("%s: expected BadEscape symlink NOT captured", mode)
		}
	}

	// 1. Archive
	bs1 := store.NewLocalFileStore(t.TempDir())
	cap1, err := NewArchiveProjectStateAdapter(bs1).Capture(req)
	if err != nil {
		t.Fatalf("archive capture: %v", err)
	}
	dst1 := t.TempDir()
	rep1 := RestoreMixed(bs1, RestoreRequest{WorkspaceDir: dst1, Artifacts: cap1.Artifacts, CurrentCompatibility: compat})
	if len(rep1.RestoredArtifacts) != 1 {
		t.Fatalf("archive restore failed: %+v", rep1)
	}
	verifyRestored(t, "archive", dst1)

	// 2. Sharded Archive
	bs2 := store.NewLocalFileStore(t.TempDir())
	cap2, err := NewArchiveProjectStateAdapter(bs2).CaptureSharded(req, 2)
	if err != nil {
		t.Fatalf("sharded capture: %v", err)
	}
	dst2 := t.TempDir()
	rep2 := RestoreMixed(bs2, RestoreRequest{WorkspaceDir: dst2, Artifacts: cap2.Artifacts, CurrentCompatibility: compat})
	if len(rep2.RestoredArtifacts) != 1 {
		t.Fatalf("sharded restore failed: %+v", rep2)
	}
	verifyRestored(t, "sharded", dst2)

	// 3. CAS
	bs3 := store.NewLocalFileStore(t.TempDir())
	cap3, err := NewContentAddressedAdapter(bs3).Capture(req)
	if err != nil {
		t.Fatalf("CAS capture: %v", err)
	}
	dst3 := t.TempDir()
	rep3 := RestoreMixed(bs3, RestoreRequest{WorkspaceDir: dst3, Artifacts: cap3.Artifacts, CurrentCompatibility: compat})
	if len(rep3.RestoredArtifacts) != 1 {
		t.Fatalf("CAS restore failed: %+v", rep3)
	}
	verifyRestored(t, "cas", dst3)
}

func TestMaliciousSymlinkRejectedOnRestore(t *testing.T) {
	// Craft a malicious ZIP containing an escaping relative symlink
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	hdr := &zip.FileHeader{Name: ".build/evil", Method: zip.Deflate}
	hdr.SetMode(os.ModeSymlink | 0o777)
	w, _ := zw.CreateHeader(hdr)
	_, _ = w.Write([]byte("../../etc/passwd"))
	_ = zw.Close()

	bs := store.NewLocalFileStore(t.TempDir())
	ref, err := bs.Put(buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	compat := model.CompatibilityRequirements{BuildSystem: "swiftpm", OSFamily: "mac", OSArch: "aarch64"}
	art := model.StateArtifact{
		SchemaVersion: model.SchemaVersionV1,
		Kind:          "OUTPUT_ARCHIVE",
		Profile:       ProfileOutputsOnly,
		LogicalPath:   ".build",
		BlobDigest:    ref.Digest,
		SizeBytes:     ref.SizeBytes,
		Compatibility: compat,
	}
	dst := t.TempDir()
	rep := RestoreMixed(bs, RestoreRequest{WorkspaceDir: dst, Artifacts: []model.StateArtifact{art}, CurrentCompatibility: compat})
	if len(rep.RestoredArtifacts) != 0 || !strings.Contains(rep.DeclinedReasons[".build"], "UNSAFE_SYMLINK_ESCAPE") {
		t.Fatalf("expected UNSAFE_SYMLINK_ESCAPE decline, got %+v", rep)
	}

	// Direct unit checks on ValidateSafeRelativeSymlink
	if r := ValidateSafeRelativeSymlink(".build", ".build/a", "/etc/passwd"); r != "UNSAFE_ABSOLUTE_SYMLINK" {
		t.Fatalf("expected UNSAFE_ABSOLUTE_SYMLINK, got %q", r)
	}
	if r := ValidateSafeRelativeSymlink(".build", ".build/a", "../src/Main.swift"); r != "UNSAFE_SYMLINK_PROTECTED_TARGET" {
		t.Fatalf("expected UNSAFE_SYMLINK_PROTECTED_TARGET, got %q", r)
	}
	if r := ValidateSafeRelativeSymlink(".build", ".build/debug", "arm64-apple-macosx/debug"); r != "" {
		t.Fatalf("expected valid internal SwiftPM symlink, got %q", r)
	}
}
