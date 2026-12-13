package projectstate

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

func TestCASRestoreSpillsToDiskUnderTightMemoryCap(t *testing.T) {
	ws := t.TempDir()
	bs := store.NewLocalFileStore(t.TempDir())
	adapter := NewContentAddressedAdapter(bs)
	// Force nearly every blob to spill to workspace-local disk instead of staying in RAM.
	adapter.MaxCacheBytes = 512

	const numModules = 32
	paths := make([]string, 0, numModules)
	sharedPayload := bytes.Repeat([]byte("S"), 4096)
	for i := 0; i < numModules; i++ {
		mod := fmt.Sprintf("mod-%03d/build", i)
		paths = append(paths, mod)
		uniqueFile := filepath.Join(ws, mod, "classes", fmt.Sprintf("U%03d.class", i))
		sharedFile := filepath.Join(ws, mod, "resources", "shared.bin")
		if err := os.MkdirAll(filepath.Dir(uniqueFile), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(sharedFile), 0o755); err != nil {
			t.Fatal(err)
		}
		uniquePayload := append([]byte(fmt.Sprintf("mod-%03d:", i)), bytes.Repeat([]byte{byte('a' + (i % 26))}, 4096)...)
		if err := os.WriteFile(uniqueFile, uniquePayload, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(sharedFile, sharedPayload, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	compat := model.CompatibilityRequirements{
		GradleVersion:    "9.7.1",
		JavaMajorVersion: "23",
		JavaVendor:       "Temurin",
		OSFamily:         "linux",
		OSArch:           "amd64",
	}
	capRep, err := adapter.Capture(CaptureRequest{
		WorkspaceDir:        ws,
		Profile:             ProfileOutputsOnly,
		Compatibility:       compat,
		AllowedLogicalPaths: paths,
	})
	if err != nil {
		t.Fatalf("Capture failed: %v", err)
	}
	if capRep.UploadedBlobs != numModules+1 {
		t.Fatalf("expected %d unique blobs, got %d", numModules+1, capRep.UploadedBlobs)
	}

	restoreWS := t.TempDir()
	resRep := adapter.Restore(RestoreRequest{
		WorkspaceDir:         restoreWS,
		Artifacts:            capRep.Artifacts,
		CurrentCompatibility: compat,
	})
	if len(resRep.DeclinedReasons) != 0 {
		t.Fatalf("unexpected declined reasons: %v", resRep.DeclinedReasons)
	}
	if resRep.RestoredFiles != numModules*2 {
		t.Fatalf("expected %d restored files, got %d", numModules*2, resRep.RestoredFiles)
	}
	if _, err := os.Stat(filepath.Join(restoreWS, ".agent-build-reuse", ".tmp")); !os.IsNotExist(err) {
		t.Fatalf("expected spill temp dir to be cleaned up after restore")
	}

	for i := 0; i < numModules; i++ {
		gotUnique, err := os.ReadFile(filepath.Join(restoreWS, fmt.Sprintf("mod-%03d/build/classes/U%03d.class", i, i)))
		if err != nil {
			t.Fatalf("missing restored unique file for mod-%03d: %v", i, err)
		}
		wantUnique := append([]byte(fmt.Sprintf("mod-%03d:", i)), bytes.Repeat([]byte{byte('a' + (i % 26))}, 4096)...)
		if !bytes.Equal(gotUnique, wantUnique) {
			t.Fatalf("unique file mismatch for mod-%03d", i)
		}
		gotShared, err := os.ReadFile(filepath.Join(restoreWS, fmt.Sprintf("mod-%03d/build/resources/shared.bin", i)))
		if err != nil {
			t.Fatalf("missing restored shared file for mod-%03d: %v", i, err)
		}
		if !bytes.Equal(gotShared, sharedPayload) {
			t.Fatalf("shared file mismatch for mod-%03d", i)
		}
	}
}

func TestSynthetic300ModuleArchiveAndCASRoundTrip(t *testing.T) {
	ws := t.TempDir()
	const numModules = 300
	paths := make([]string, 0, numModules)
	for i := 0; i < numModules; i++ {
		mod := fmt.Sprintf("m%04d/build", i)
		paths = append(paths, mod)
		f := filepath.Join(ws, mod, "libs", fmt.Sprintf("m%04d.jar", i))
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte(fmt.Sprintf("jar-bytes-%04d", i)), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	compat := model.CompatibilityRequirements{
		GradleVersion:    "9.7.1",
		JavaMajorVersion: "23",
		JavaVendor:       "Temurin",
		OSFamily:         "linux",
		OSArch:           "amd64",
	}

	bs := store.NewLocalFileStore(t.TempDir())
	arch := NewArchiveProjectStateAdapter(bs)
	capArch, err := arch.Capture(CaptureRequest{
		WorkspaceDir:        ws,
		Profile:             ProfileOutputsOnly,
		Compatibility:       compat,
		AllowedLogicalPaths: paths,
	})
	if err != nil {
		t.Fatalf("archive capture failed: %v", err)
	}
	resArch := arch.Restore(RestoreRequest{
		WorkspaceDir:         t.TempDir(),
		Artifacts:            capArch.Artifacts,
		CurrentCompatibility: compat,
	})
	if len(resArch.RestoredArtifacts) != numModules || len(resArch.DeclinedReasons) != 0 {
		t.Fatalf("archive restore mismatch: restored=%d declined=%v", len(resArch.RestoredArtifacts), resArch.DeclinedReasons)
	}

	cas := NewContentAddressedAdapter(store.NewLocalFileStore(t.TempDir()))
	cas.MaxCacheBytes = 4096 // force disk spill across 300 modules
	capCAS, err := cas.Capture(CaptureRequest{
		WorkspaceDir:        ws,
		Profile:             ProfileOutputsOnly,
		Compatibility:       compat,
		AllowedLogicalPaths: paths,
	})
	if err != nil {
		t.Fatalf("cas capture failed: %v", err)
	}
	resCAS := cas.Restore(RestoreRequest{
		WorkspaceDir:         t.TempDir(),
		Artifacts:            capCAS.Artifacts,
		CurrentCompatibility: compat,
	})
	if len(resCAS.RestoredArtifacts) != numModules || len(resCAS.DeclinedReasons) != 0 {
		t.Fatalf("cas restore mismatch: restored=%d declined=%v", len(resCAS.RestoredArtifacts), resCAS.DeclinedReasons)
	}
}
