package projectstate

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

func TestMtimeAndExecutableBitPreservedAcrossArchiveShardedAndCAS(t *testing.T) {
	srcWS := t.TempDir()
	outDir := filepath.Join(srcWS, ".build", "debug")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	binPath := filepath.Join(outDir, "MyTool")
	if err := os.WriteFile(binPath, []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Set a specific non-epoch timestamp (ZIP has 2-second DOS resolution)
	targetTime := time.Date(2026, 3, 14, 10, 20, 30, 0, time.UTC)
	if err := os.Chtimes(binPath, targetTime, targetTime); err != nil {
		t.Fatal(err)
	}

	compat := model.CompatibilityRequirements{
		BuildSystem:  "swiftpm",
		SwiftVersion: "6.0.3",
		OSFamily:     "mac",
		OSArch:       "aarch64",
	}
	req := CaptureRequest{
		WorkspaceDir:        srcWS,
		Profile:             ProfileOutputsOnly,
		Compatibility:       compat,
		AllowedLogicalPaths: []string{".build"},
		PreserveMtimes:      true,
	}

	// 1. Archive capture & restore
	bs1 := store.NewLocalFileStore(t.TempDir())
	cap1, err := NewArchiveProjectStateAdapter(bs1).Capture(req)
	if err != nil {
		t.Fatalf("archive capture: %v", err)
	}
	dst1 := t.TempDir()
	rep1 := NewArchiveProjectStateAdapter(bs1).Restore(RestoreRequest{
		WorkspaceDir:         dst1,
		Artifacts:            cap1.Artifacts,
		CurrentCompatibility: compat,
	})
	if len(rep1.RestoredArtifacts) != 1 {
		t.Fatalf("archive restore failed: %+v", rep1)
	}
	st1, err := os.Stat(filepath.Join(dst1, ".build", "debug", "MyTool"))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && st1.Mode().Perm()&0o111 == 0 {
		t.Fatalf("archive restore lost executable bit: %v", st1.Mode())
	}
	if diff := st1.ModTime().UTC().Sub(targetTime); diff < -2*time.Second || diff > 2*time.Second {
		t.Fatalf("archive restore lost mtime: got %v want ~%v", st1.ModTime().UTC(), targetTime)
	}

	// 2. Sharded archive capture & restore
	bs2 := store.NewLocalFileStore(t.TempDir())
	cap2, err := NewArchiveProjectStateAdapter(bs2).CaptureSharded(req, 2)
	if err != nil {
		t.Fatalf("sharded capture: %v", err)
	}
	dst2 := t.TempDir()
	rep2 := RestoreMixed(bs2, RestoreRequest{
		WorkspaceDir:         dst2,
		Artifacts:            cap2.Artifacts,
		CurrentCompatibility: compat,
	})
	if len(rep2.RestoredArtifacts) != 1 {
		t.Fatalf("sharded restore failed: %+v", rep2)
	}
	st2, err := os.Stat(filepath.Join(dst2, ".build", "debug", "MyTool"))
	if err != nil {
		t.Fatal(err)
	}
	if (runtime.GOOS != "windows" && st2.Mode().Perm()&0o111 == 0) || st2.ModTime().UTC().Sub(targetTime).Abs() > 2*time.Second {
		t.Fatalf("sharded restore lost mode/mtime: mode=%v mtime=%v", st2.Mode(), st2.ModTime().UTC())
	}

	// 3. CAS capture & restore (exact nanosecond mtime!)
	bs3 := store.NewLocalFileStore(t.TempDir())
	cap3, err := NewContentAddressedAdapter(bs3).Capture(req)
	if err != nil {
		t.Fatalf("CAS capture: %v", err)
	}
	dst3 := t.TempDir()
	rep3 := RestoreMixed(bs3, RestoreRequest{
		WorkspaceDir:         dst3,
		Artifacts:            cap3.Artifacts,
		CurrentCompatibility: compat,
	})
	if len(rep3.RestoredArtifacts) != 1 {
		t.Fatalf("CAS restore failed: %+v", rep3)
	}
	st3, err := os.Stat(filepath.Join(dst3, ".build", "debug", "MyTool"))
	if err != nil {
		t.Fatal(err)
	}
	if (runtime.GOOS != "windows" && st3.Mode().Perm()&0o111 == 0) || !st3.ModTime().UTC().Equal(targetTime) {
		t.Fatalf("CAS restore lost mode/mtime: mode=%v mtime=%v want=%v", st3.Mode(), st3.ModTime().UTC(), targetTime)
	}
}
