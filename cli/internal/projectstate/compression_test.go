package projectstate

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

func TestCompressionModesAutoFastNone(t *testing.T) {
	ws := t.TempDir()
	outDir := filepath.Join(ws, "app", "build", "outputs")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "lib.jar"), bytes.Repeat([]byte("PK0123456789"), 200), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "meta.json"), bytes.Repeat([]byte(`{"key":"value"}`), 200), 0o644); err != nil {
		t.Fatal(err)
	}

	compat := model.CompatibilityRequirements{BuildSystem: "gradle", GradleVersion: "9.7.1"}
	inspectMethods := func(mode string) map[string]uint16 {
		bs := store.NewLocalFileStore(t.TempDir())
		adapter := NewArchiveProjectStateAdapter(bs)
		rep, err := adapter.CaptureSharded(CaptureRequest{
			WorkspaceDir:        ws,
			Profile:             ProfileOutputsOnly,
			Compatibility:       compat,
			AllowedLogicalPaths: []string{"app/build"},
			Compression:         mode,
		}, 4)
		if err != nil {
			t.Fatalf("CaptureSharded(%s): %v", mode, err)
		}
		methods := map[string]uint16{}
		for _, a := range rep.Artifacts {
			raw, err := bs.Get(a.BlobDigest)
			if err != nil {
				t.Fatal(err)
			}
			zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range zr.File {
				if f.Name == shardManifestEntryName || f.FileInfo().IsDir() {
					continue
				}
				methods[filepath.Base(f.Name)] = f.Method
			}
		}
		// Verify round-trip restore succeeds
		restoreWS := t.TempDir()
		res := adapter.RestoreSharded(RestoreRequest{
			WorkspaceDir:         restoreWS,
			Artifacts:            rep.Artifacts,
			CurrentCompatibility: compat,
		})
		if len(res.DeclinedReasons) != 0 || res.RestoredFiles != 2 {
			t.Fatalf("restore(%s) failed: files=%d declined=%v", mode, res.RestoredFiles, res.DeclinedReasons)
		}
		return methods
	}

	autoMethods := inspectMethods(CompressionAuto)
	if autoMethods["lib.jar"] != zip.Store {
		t.Fatalf("expected auto mode to Store .jar, got method=%d", autoMethods["lib.jar"])
	}
	if autoMethods["meta.json"] != zip.Deflate {
		t.Fatalf("expected auto mode to Deflate .json, got method=%d", autoMethods["meta.json"])
	}

	fastMethods := inspectMethods(CompressionFast)
	if fastMethods["lib.jar"] != zip.Deflate || fastMethods["meta.json"] != zip.Deflate {
		t.Fatalf("expected fast mode to Deflate all files, got %v", fastMethods)
	}

	noneMethods := inspectMethods(CompressionNone)
	if noneMethods["lib.jar"] != zip.Store || noneMethods["meta.json"] != zip.Store {
		t.Fatalf("expected none mode to Store all files, got %v", noneMethods)
	}

	if _, ok := NormalizeCompressionMode("invalid"); ok {
		t.Fatalf("expected invalid compression mode to be rejected")
	}
}
