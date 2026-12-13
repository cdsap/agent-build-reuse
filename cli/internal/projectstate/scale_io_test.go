package projectstate

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

func TestSameFilesystemAtomicStagingAndParallelArchiveRestore(t *testing.T) {
	ws := t.TempDir()
	bs := store.NewLocalFileStore(t.TempDir())
	adapter := NewArchiveProjectStateAdapter(bs)

	const numModules = 64
	paths := make([]string, 0, numModules)
	for i := 0; i < numModules; i++ {
		mod := fmt.Sprintf("mod-%03d/build", i)
		paths = append(paths, mod)
		cls := filepath.Join(ws, mod, "classes", fmt.Sprintf("C%03d.class", i))
		if err := os.MkdirAll(filepath.Dir(cls), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cls, []byte(fmt.Sprintf("bytecode-%03d", i)), 0o644); err != nil {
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
	if len(capRep.Artifacts) != numModules {
		t.Fatalf("expected %d artifacts, got %d", numModules, len(capRep.Artifacts))
	}

	restoreWS := t.TempDir()
	// Pre-populate a few existing outputs so backup-and-swap runs through moveCrossDeviceSafe too.
	existing := filepath.Join(restoreWS, "mod-000/build/stale.txt")
	if err := os.MkdirAll(filepath.Dir(existing), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(existing, []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}

	beforeFallback := crossDeviceFallbackCount.Load()
	resRep := adapter.Restore(RestoreRequest{
		WorkspaceDir:         restoreWS,
		Artifacts:            capRep.Artifacts,
		CurrentCompatibility: compat,
	})
	afterFallback := crossDeviceFallbackCount.Load()

	if len(resRep.DeclinedReasons) != 0 {
		t.Fatalf("unexpected declined reasons: %v", resRep.DeclinedReasons)
	}
	if len(resRep.RestoredArtifacts) != numModules {
		t.Fatalf("expected %d restored artifacts, got %d", numModules, len(resRep.RestoredArtifacts))
	}
	if afterFallback != beforeFallback {
		t.Fatalf("expected zero cross-device copy fallbacks on same-FS staging, got %d", afterFallback-beforeFallback)
	}
	// Stale file should be replaced atomically and .tmp dir cleaned up.
	if _, err := os.Stat(existing); !os.IsNotExist(err) {
		t.Fatalf("expected stale file to be replaced atomically")
	}
	if _, err := os.Stat(filepath.Join(restoreWS, ".agent-build-reuse", ".tmp")); !os.IsNotExist(err) {
		t.Fatalf("expected workspace .tmp staging root to be removed after restore")
	}
	for i := 0; i < numModules; i++ {
		if resRep.RestoredArtifacts[i].LogicalPath != fmt.Sprintf("mod-%03d/build", i) {
			t.Fatalf("non-deterministic artifact order at %d: %s", i, resRep.RestoredArtifacts[i].LogicalPath)
		}
		got, err := os.ReadFile(filepath.Join(restoreWS, fmt.Sprintf("mod-%03d/build/classes/C%03d.class", i, i)))
		if err != nil {
			t.Fatalf("missing restored file for mod-%03d: %v", i, err)
		}
		if string(got) != fmt.Sprintf("bytecode-%03d", i) {
			t.Fatalf("corrupted content for mod-%03d: %q", i, string(got))
		}
	}
}

func TestParallelCASScanAndRestoreSameFilesystem(t *testing.T) {
	ws := t.TempDir()
	bs := store.NewLocalFileStore(t.TempDir())
	adapter := NewContentAddressedAdapter(bs)

	const numModules = 64
	paths := make([]string, 0, numModules)
	for i := 0; i < numModules; i++ {
		mod := fmt.Sprintf("svc-%03d/build", i)
		paths = append(paths, mod)
		cls := filepath.Join(ws, mod, "classes", fmt.Sprintf("S%03d.class", i))
		shared := filepath.Join(ws, mod, "resources", "shared.txt")
		if err := os.MkdirAll(filepath.Dir(cls), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(shared), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cls, []byte(fmt.Sprintf("svc-code-%03d", i)), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(shared, []byte("identical-across-all-modules"), 0o644); err != nil {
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
		t.Fatalf("CAS Capture failed: %v", err)
	}
	// 64 unique class files + 1 shared resource file = 65 unique file blobs.
	if capRep.UploadedBlobs != numModules+1 {
		t.Fatalf("expected %d unique uploaded blobs, got %d", numModules+1, capRep.UploadedBlobs)
	}

	restoreWS := t.TempDir()
	beforeFallback := crossDeviceFallbackCount.Load()
	resRep := adapter.Restore(RestoreRequest{
		WorkspaceDir:         restoreWS,
		Artifacts:            capRep.Artifacts,
		CurrentCompatibility: compat,
	})
	afterFallback := crossDeviceFallbackCount.Load()

	if len(resRep.DeclinedReasons) != 0 {
		t.Fatalf("unexpected declined reasons: %v", resRep.DeclinedReasons)
	}
	if resRep.RestoredFiles != numModules*2 {
		t.Fatalf("expected %d restored files, got %d", numModules*2, resRep.RestoredFiles)
	}
	if afterFallback != beforeFallback {
		t.Fatalf("expected zero cross-device copy fallbacks on CAS restore, got %d", afterFallback-beforeFallback)
	}
}

func TestHasOverlappingRoots(t *testing.T) {
	if hasOverlappingRoots([]string{"a/build", "b/build", "a-2/build"}) {
		t.Fatal("expected disjoint roots to report false")
	}
	if !hasOverlappingRoots([]string{"a/build", "a/build/classes"}) {
		t.Fatal("expected parent/child roots to report true")
	}
	if !hasOverlappingRoots([]string{"a/build", "a/build"}) {
		t.Fatal("expected duplicate roots to report true")
	}
}
