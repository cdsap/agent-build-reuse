package store_test

import (
	"bytes"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/server"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

func TestCachingBlobStoreHitsDeltaBatchRecoveryAndPrune(t *testing.T) {
	repoID := "org/local-cas-demo"
	srv := server.NewScopedServer(
		store.NewLocalObjectStore(t.TempDir()),
		[]server.ScopedToken{
			{Token: "tok", Subject: "ci", RepositoryID: repoID, Namespace: "default", Roles: []string{server.RoleProducerWrite, server.RoleCIRead}},
		},
		"sec",
	)
	srv.Logger = nil
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	remote, err := store.NewHttpRemoteCheckpointStore(ts.URL, repoID, "default", "tok", "sec")
	if err != nil {
		t.Fatal(err)
	}

	b1 := bytes.Repeat([]byte("1"), 1024)
	b2 := bytes.Repeat([]byte("2"), 1024)
	b3 := bytes.Repeat([]byte("3"), 1024)
	r1, err := remote.Put(b1)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := remote.Put(b2)
	if err != nil {
		t.Fatal(err)
	}
	r3, err := remote.Put(b3)
	if err != nil {
		t.Fatal(err)
	}

	cacheDir := t.TempDir()
	cached := store.NewCachingBlobStore(remote, cacheDir, 2048)

	// 1. Cold Get(r1): miss -> fetches from upstream & populates local cache.
	got1, err := cached.Get(r1.Digest)
	if err != nil || !bytes.Equal(got1, b1) {
		t.Fatalf("cold Get failed: err=%v", err)
	}
	if srv.Metrics.BlobHits.Load() != 1 || cached.LocalMisses.Load() != 1 {
		t.Fatalf("expected 1 upstream hit / 1 local miss, got %d / %d", srv.Metrics.BlobHits.Load(), cached.LocalMisses.Load())
	}

	// 2. Warm Get(r1): local hit -> ZERO upstream calls!
	got1Again, err := cached.Get(r1.Digest)
	if err != nil || !bytes.Equal(got1Again, b1) {
		t.Fatalf("warm Get failed: err=%v", err)
	}
	if srv.Metrics.BlobHits.Load() != 1 || cached.LocalHits.Load() != 1 {
		t.Fatalf("expected zero additional upstream hits on local cache hit, got upstream=%d localHits=%d",
			srv.Metrics.BlobHits.Load(), cached.LocalHits.Load())
	}

	// 3. Delta GetBatch([r1, r2, r3]): r1 served locally, only r2 & r3 fetched from upstream!
	batchMap, err := cached.GetBatch([]string{r1.Digest, r2.Digest, r3.Digest})
	if err != nil || len(batchMap) != 3 {
		t.Fatalf("GetBatch failed: len=%d err=%v", len(batchMap), err)
	}
	// Upstream hits should increase by 2 (only r2 and r3), not 3!
	if srv.Metrics.BlobHits.Load() != 3 || srv.Metrics.CasBatchGets.Load() != 1 {
		t.Fatalf("expected delta GetBatch to fetch only 2 misses upstream, got blobHits=%d batchGets=%d",
			srv.Metrics.BlobHits.Load(), srv.Metrics.CasBatchGets.Load())
	}

	// 4. Corrupt local file for r2 -> Get auto-recovers from upstream and repairs local cache!
	hex2, _ := model.SHA256Hex(r2.Digest)
	localPath2 := filepath.Join(cacheDir, "blobs", "sha256", hex2[:2], hex2)
	if err := os.WriteFile(localPath2, []byte("corrupted-local-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	recovered, err := cached.Get(r2.Digest)
	if err != nil || !bytes.Equal(recovered, b2) {
		t.Fatalf("expected auto-recovery from corrupted local blob, err=%v", err)
	}
	repaired, _ := os.ReadFile(localPath2)
	if !bytes.Equal(repaired, b2) {
		t.Fatal("expected local cache file to be repaired after upstream recovery")
	}

	// 5. Prune respects MaxBytes=2048 (3 x 1024B = 3072B -> evicts oldest 1 file to <= 2048B)
	hex1, _ := model.SHA256Hex(r1.Digest)
	localPath1 := filepath.Join(cacheDir, "blobs", "sha256", hex1[:2], hex1)
	oldTime := time.Now().Add(-10 * time.Minute)
	_ = os.Chtimes(localPath1, oldTime, oldTime)

	evicted, freed, err := cached.Prune()
	if err != nil {
		t.Fatalf("Prune failed: %v", err)
	}
	if evicted != 1 || freed != 1024 {
		t.Fatalf("expected 1 evicted file (1024B), got evicted=%d freed=%d", evicted, freed)
	}
	if _, err := os.Stat(localPath1); !os.IsNotExist(err) {
		t.Fatal("expected oldest file (r1) to be evicted by Prune")
	}
}
