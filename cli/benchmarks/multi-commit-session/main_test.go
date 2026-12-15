package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestSessionTransports(t *testing.T) {
	for _, variant := range []string{"archive", "cas", "cas-local"} {
		t.Run(variant, func(t *testing.T) {
			root := t.TempDir()
			h := newHarness(filepath.Join(root, "store"))
			defer h.http.Close()
			producer := filepath.Join(root, "producer")
			path := "module/build/classes/kotlin/main"
			if err := os.MkdirAll(filepath.Join(producer, path), 0755); err != nil {
				t.Fatal(err)
			}
			write := func(name, value string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(producer, path, name), []byte(value), 0644); err != nil {
					t.Fatal(err)
				}
			}
			write("Stable.class", "unchanged bytecode")
			write("Edited.class", "version 1")
			first, err := h.run(request{Operation: "capture", Variant: variant, Workspace: producer, Paths: []string{path}})
			if err != nil {
				t.Fatal(err)
			}
			if first.StorageBytes == 0 || first.Files != 2 {
				t.Fatalf("invalid first capture: %+v", first)
			}
			write("Edited.class", "version 2")
			second, err := h.run(request{Operation: "capture", Variant: variant, Workspace: producer, Paths: []string{path}})
			if err != nil {
				t.Fatal(err)
			}
			if second.StorageBytes <= first.StorageBytes {
				t.Fatalf("store did not retain prior snapshot: %+v -> %+v", first, second)
			}
			if variant != "archive" {
				if second.DedupBlobs != 1 || second.UploadedBlobs != 1 || second.DedupBytes != int64(len("unchanged bytecode")) {
					t.Fatalf("bad cross-commit dedup: %+v", second)
				}
				if second.Requests["POST missing"] == 0 || second.Requests["POST batch-put"] == 0 {
					t.Fatalf("batch capture not exercised: %+v", second.Requests)
				}
			}
			consumer := filepath.Join(root, "consumer")
			cache := ""
			if variant == "cas-local" {
				cache = filepath.Join(root, "cache")
			}
			for attempt := 0; attempt < 2; attempt++ {
				if err := os.RemoveAll(consumer); err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(consumer, 0755); err != nil {
					t.Fatal(err)
				}
				rep, err := h.run(request{Operation: "restore", Variant: variant, Workspace: consumer, LocalCache: cache})
				if err != nil {
					t.Fatal(err)
				}
				for name, want := range map[string]string{"Stable.class": "unchanged bytecode", "Edited.class": "version 2"} {
					data, err := os.ReadFile(filepath.Join(consumer, path, name))
					if err != nil || string(data) != want {
						t.Fatalf("restored %s = %q, err=%v", name, data, err)
					}
				}
				if variant == "cas-local" && attempt == 1 && (len(rep.Requests) != 0 || rep.LocalCacheBytes == 0) {
					t.Fatalf("warm restore contacted server or empty cache: %+v", rep)
				}
				if variant == "cas" && rep.Requests["POST batch-get"] == 0 {
					t.Fatalf("batch restore not exercised: %+v", rep.Requests)
				}
			}
		})
	}
}

func TestRejectsInvalidRequests(t *testing.T) {
	h := newHarness(t.TempDir())
	defer h.http.Close()
	for _, req := range []request{{Variant: "unknown", Operation: "capture"}, {Variant: "cas", Operation: "restore"}, {Variant: "cas", Operation: "other"}} {
		if _, err := h.run(req); err == nil {
			t.Fatalf("accepted invalid request %+v", req)
		}
	}
}

func TestTwentyFourRootsUseSixteenShards(t *testing.T) {
	root := t.TempDir()
	h := newHarness(filepath.Join(root, "store"))
	defer h.http.Close()
	producer := filepath.Join(root, "producer")
	var paths []string
	for i := 0; i < 24; i++ {
		path := fmt.Sprintf("module-%d/build/classes", i)
		paths = append(paths, path)
		if err := os.MkdirAll(filepath.Join(producer, path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(producer, path, "Output.class"), []byte(path), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.run(request{Operation: "capture", Variant: "archive", Workspace: producer, Paths: paths}); err != nil {
		t.Fatal(err)
	}
	if got := len(h.artifacts["archive"]); got != 16 {
		t.Fatalf("got %d archive shards, want 16", got)
	}
	if _, err := h.run(request{Operation: "capture", Variant: "cas", Workspace: producer, Paths: paths}); err == nil {
		t.Fatal("allowed variants to share a deduplicating backend")
	}
}
