package projectstate

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

func TestFileLevelParallelShardingRoundTripSymlinksMtimesAndFailClosed(t *testing.T) {
	ws := t.TempDir()
	outRoot := filepath.Join(ws, ".build", "arm64-apple-macosx", "debug")
	if err := os.MkdirAll(outRoot, 0o755); err != nil {
		t.Fatal(err)
	}

	// Create 24 files of varying sizes + 1 executable + 1 safe relative symlink inside a SINGLE root `.build`.
	fixedTime := time.Date(2026, 2, 10, 14, 30, 0, 0, time.UTC)
	for i := 0; i < 24; i++ {
		p := filepath.Join(outRoot, fmt.Sprintf("mod-%02d.o", i))
		data := make([]byte, (i+1)*2048)
		for j := range data {
			data[j] = byte((i + j) % 251)
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, fixedTime, fixedTime); err != nil {
			t.Fatal(err)
		}
	}
	binPath := filepath.Join(outRoot, "MyTool")
	if err := os.WriteFile(binPath, []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(binPath, fixedTime, fixedTime); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("arm64-apple-macosx/debug", filepath.Join(ws, ".build", "debug")); err != nil {
		t.Fatal(err)
	}

	blobStore := store.NewLocalFileStore(t.TempDir())
	adapter := NewArchiveProjectStateAdapter(blobStore)
	compat := model.CompatibilityRequirements{
		BuildSystem:  "swiftpm",
		SwiftVersion: "6.3.3",
		OSFamily:     "mac",
		OSArch:       "aarch64",
	}

	capRep, err := adapter.CaptureSharded(CaptureRequest{
		WorkspaceDir:        ws,
		Profile:             ProfileOutputsOnly,
		Compatibility:       compat,
		AllowedLogicalPaths: []string{".build"},
	}, 8)
	if err != nil {
		t.Fatalf("CaptureSharded: %v", err)
	}
	if len(capRep.Artifacts) != 8 {
		t.Fatalf("expected 8 file-level shards for single root .build, got %d", len(capRep.Artifacts))
	}

	// Restore into a brand-new clean workspace.
	ws2 := t.TempDir()
	resRep := adapter.RestoreSharded(RestoreRequest{
		WorkspaceDir:         ws2,
		Artifacts:            capRep.Artifacts,
		CurrentCompatibility: compat,
	})
	if len(resRep.DeclinedReasons) != 0 || len(resRep.RestoredArtifacts) != 8 {
		t.Fatalf("unexpected RestoreSharded: restored=%d declined=%v", len(resRep.RestoredArtifacts), resRep.DeclinedReasons)
	}

	// Verify all 24 object files, executable bit, mtime, and relative symlink survived.
	for i := 0; i < 24; i++ {
		p := filepath.Join(ws2, ".build", "arm64-apple-macosx", "debug", fmt.Sprintf("mod-%02d.o", i))
		st, err := os.Stat(p)
		if err != nil {
			t.Fatalf("missing restored file %s: %v", p, err)
		}
		if st.Size() != int64((i+1)*2048) {
			t.Fatalf("size mismatch for %s: got %d", p, st.Size())
		}
		if diff := st.ModTime().UTC().Sub(fixedTime); diff < -2*time.Second || diff > 2*time.Second {
			t.Fatalf("mtime not preserved for %s: got %v want %v", p, st.ModTime().UTC(), fixedTime)
		}
	}
	binSt, err := os.Stat(filepath.Join(ws2, ".build", "arm64-apple-macosx", "debug", "MyTool"))
	if err != nil || (runtime.GOOS != "windows" && binSt.Mode().Perm()&0o111 == 0) {
		t.Fatalf("expected +x preserved on MyTool, err=%v mode=%v", err, binSt)
	}
	linkTarget, err := os.Readlink(filepath.Join(ws2, ".build", "debug"))
	if err != nil || filepath.ToSlash(linkTarget) != "arm64-apple-macosx/debug" {
		t.Fatalf("expected relative symlink preserved, got %q err=%v", linkTarget, err)
	}

	// Fail-closed test: corrupt one shard's digest and verify the shared `.build` root is NOT partially installed.
	ws3 := t.TempDir()
	badArts := append([]model.StateArtifact(nil), capRep.Artifacts...)
	badArts[3].BlobDigest = "sha256:0000000000000000000000000000000000000000000000000000000000000000"
	failRep := adapter.RestoreSharded(RestoreRequest{
		WorkspaceDir:         ws3,
		Artifacts:            badArts,
		CurrentCompatibility: compat,
	})
	if len(failRep.RestoredArtifacts) != 0 {
		t.Fatalf("expected 0 restored artifacts when one split-root shard is missing, got %d", len(failRep.RestoredArtifacts))
	}
	if _, err := os.Stat(filepath.Join(ws3, ".build")); !os.IsNotExist(err) {
		t.Fatalf("expected fail-closed: .build must not be partially installed on shard failure")
	}
}
