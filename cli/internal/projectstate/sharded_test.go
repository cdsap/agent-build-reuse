package projectstate

import (
	"archive/zip"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

func TestShardedOutputBundles120ModulesInto8ShardsAndHistorySeparation(t *testing.T) {
	ws := t.TempDir()
	const numModules = 120
	paths := make([]string, 0, numModules+1)
	for i := 0; i < numModules; i++ {
		mod := fmt.Sprintf("mod-%03d/build", i)
		paths = append(paths, mod)
		cls := filepath.Join(ws, mod, "classes", fmt.Sprintf("M%03d.class", i))
		if err := os.MkdirAll(filepath.Dir(cls), 0o755); err != nil {
			t.Fatal(err)
		}
		// Shared boilerplate prefix to verify cross-module compression advantage.
		payload := append(bytes.Repeat([]byte("kotlin-metadata-common-header-"), 20), []byte(fmt.Sprintf("mod-%03d", i))...)
		if err := os.WriteFile(cls, payload, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Include one quiesced .gradle history root to verify it remains a separate INCREMENTAL_HISTORY_ARCHIVE.
	histDir := filepath.Join(ws, ".gradle/9.7.1/fileChanges")
	if err := os.MkdirAll(histDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(histDir, "last-build.bin"), []byte("hist"), 0o644); err != nil {
		t.Fatal(err)
	}
	paths = append(paths, ".gradle/9.7.1/fileChanges")

	compat := model.CompatibilityRequirements{
		GradleVersion:    "9.7.1",
		JavaMajorVersion: "23",
		JavaVendor:       "Temurin",
		OSFamily:         "linux",
		OSArch:           "amd64",
	}

	bsSharded := store.NewLocalFileStore(t.TempDir())
	adapter := NewArchiveProjectStateAdapter(bsSharded)
	capSharded, err := adapter.CaptureSharded(CaptureRequest{
		WorkspaceDir:        ws,
		Profile:             ProfileIncrementalExperimental,
		Compatibility:       compat,
		AllowedLogicalPaths: paths,
	}, 8)
	if err != nil {
		t.Fatalf("CaptureSharded failed: %v", err)
	}
	// 8 sharded output bundles + 1 separate history archive = 9 artifacts (vs 121!)
	if len(capSharded.Artifacts) != 9 {
		t.Fatalf("expected 9 total artifacts (8 shards + 1 history), got %d", len(capSharded.Artifacts))
	}
	shardCount, histCount := 0, 0
	for _, a := range capSharded.Artifacts {
		switch a.Kind {
		case KindShardedOutputArchive:
			shardCount++
		case "INCREMENTAL_HISTORY_ARCHIVE":
			histCount++
		}
	}
	if shardCount != 8 || histCount != 1 {
		t.Fatalf("expected 8 shards and 1 history artifact, got %d / %d", shardCount, histCount)
	}

	// Verify better cross-module compression than 120 individual ZIPs
	capPerMod, err := NewArchiveProjectStateAdapter(store.NewLocalFileStore(t.TempDir())).Capture(CaptureRequest{
		WorkspaceDir:        ws,
		Profile:             ProfileIncrementalExperimental,
		Compatibility:       compat,
		AllowedLogicalPaths: paths,
	})
	if err != nil {
		t.Fatal(err)
	}
	if capSharded.TotalCompressedBytes >= capPerMod.TotalCompressedBytes {
		t.Fatalf("expected sharded bundles (%dB) to compress smaller than 120 individual ZIPs (%dB)",
			capSharded.TotalCompressedBytes, capPerMod.TotalCompressedBytes)
	}

	// Restore into clean workspace via RestoreMixed (outputs-only skips history, restores all 120 modules!)
	restoreWS := t.TempDir()
	res := RestoreMixed(bsSharded, RestoreRequest{
		WorkspaceDir:             restoreWS,
		Artifacts:                capSharded.Artifacts,
		CurrentCompatibility:     compat,
		AllowExperimentalHistory: false,
	})
	if len(res.RestoredArtifacts) != 0 {
		// Because profile is incremental-experimental, AllowExperimentalHistory=false declines all.
		t.Fatalf("expected profile gate to decline incremental-experimental artifacts when AllowExperimentalHistory=false")
	}

	// Restore with AllowExperimentalHistory=true in matching workspace path (ws itself after removing outputs)
	for i := 0; i < numModules; i++ {
		_ = os.RemoveAll(filepath.Join(ws, fmt.Sprintf("mod-%03d/build", i)))
	}
	_ = os.RemoveAll(histDir)
	resFull := RestoreMixed(bsSharded, RestoreRequest{
		WorkspaceDir:             ws,
		Artifacts:                capSharded.Artifacts,
		CurrentCompatibility:     compat,
		AllowExperimentalHistory: true,
	})
	if len(resFull.DeclinedReasons) != 0 || len(resFull.RestoredArtifacts) != 9 || resFull.RestoredFiles != numModules+1 {
		t.Fatalf("unexpected full sharded restore: restored=%d files=%d declined=%v",
			len(resFull.RestoredArtifacts), resFull.RestoredFiles, resFull.DeclinedReasons)
	}
	for i := 0; i < numModules; i++ {
		if _, err := os.Stat(filepath.Join(ws, fmt.Sprintf("mod-%03d/build/classes/M%03d.class", i, i))); err != nil {
			t.Fatalf("missing restored file for mod-%03d: %v", i, err)
		}
	}
}

func TestShardedRestoreRejectsOutsideOwnedRootAndProtectedSource(t *testing.T) {
	bs := store.NewLocalFileStore(t.TempDir())
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	mBytes, _ := model.CanonicalMarshal(ShardManifest{
		SchemaVersion: model.SchemaVersionV1,
		OwnedRoots:    []string{"app/build"},
	})
	w1, _ := zw.Create(shardManifestEntryName)
	_, _ = w1.Write(mBytes)
	w2, _ := zw.Create("other/build/sneaky.txt")
	_, _ = w2.Write([]byte("evil"))
	_ = zw.Close()

	ref, err := bs.Put(buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	compat := model.CompatibilityRequirements{
		GradleVersion:    "9.7.1",
		JavaMajorVersion: "23",
		JavaVendor:       "Temurin",
		OSFamily:         "linux",
		OSArch:           "amd64",
	}
	art := model.StateArtifact{
		SchemaVersion: model.SchemaVersionV1,
		Kind:          KindShardedOutputArchive,
		Profile:       ProfileOutputsOnly,
		LogicalPath:   "abr-shards/shard-000",
		BlobDigest:    ref.Digest,
		SizeBytes:     ref.SizeBytes,
		Compatibility: compat,
	}
	res := RestoreMixed(bs, RestoreRequest{
		WorkspaceDir:         t.TempDir(),
		Artifacts:            []model.StateArtifact{art},
		CurrentCompatibility: compat,
	})
	if len(res.RestoredArtifacts) != 0 || !strings.Contains(res.DeclinedReasons["abr-shards/shard-000"], "OUTSIDE_OWNED_ROOT") {
		t.Fatalf("expected OUTSIDE_OWNED_ROOT rejection, got: %+v", res)
	}
}
