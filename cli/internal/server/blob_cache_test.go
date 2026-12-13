package server_test

import (
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/server"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

type countingObjectStore struct {
	store.ObjectStore
	existsCalls atomic.Int64
}

func (c *countingObjectStore) ExistsObject(key string) (bool, error) {
	c.existsCalls.Add(1)
	return c.ObjectStore.ExistsObject(key)
}

func TestScopedServerImmutableBlobPresenceCacheEliminatesRedundantExistsCalls(t *testing.T) {
	backing := &countingObjectStore{ObjectStore: store.NewLocalObjectStore(t.TempDir())}
	repoID := "org/cache-demo"
	srv := server.NewScopedServer(
		backing,
		[]server.ScopedToken{
			{Token: "tok", Subject: "agent", RepositoryID: repoID, Namespace: "default", Roles: []string{server.RoleProducerWrite, server.RoleCIRead}},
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

	b1 := []byte("immutable-blob-1")
	b2 := []byte("immutable-blob-2")
	d1 := model.SHA256Bytes(b1)
	d2 := model.SHA256Bytes(b2)

	// 1. Query missing BEFORE upload: must hit backing store (negative results never cached).
	m1, err := remote.FindMissing([]string{d1, d2})
	if err != nil || !m1[d1] || !m1[d2] {
		t.Fatalf("expected both blobs missing initially: m=%v err=%v", m1, err)
	}
	if backing.existsCalls.Load() != 2 {
		t.Fatalf("expected 2 backing ExistsObject calls, got %d", backing.existsCalls.Load())
	}

	// 2. Upload both blobs: populates positive presence cache.
	if _, err := remote.Put(b1); err != nil {
		t.Fatal(err)
	}
	if _, err := remote.Put(b2); err != nil {
		t.Fatal(err)
	}

	// 3. Re-query FindMissing AND Exists: ZERO additional backing ExistsObject calls!
	before := backing.existsCalls.Load()
	m2, err := remote.FindMissing([]string{d1, d2})
	if err != nil || len(m2) != 0 {
		t.Fatalf("expected 0 missing after upload: m=%v err=%v", m2, err)
	}
	ok, err := remote.Exists(d1)
	if err != nil || !ok {
		t.Fatalf("expected Exists(d1)=true, got ok=%v err=%v", ok, err)
	}
	if backing.existsCalls.Load() != before {
		t.Fatalf("expected 0 additional backing ExistsObject calls due to positive cache, got %d", backing.existsCalls.Load()-before)
	}

	// 4. Enforce MaxCasMissingDigests server limit cleanly.
	srv.MaxCasMissingDigests = 1
	if _, err := remote.FindMissing([]string{d1, d2}); err == nil {
		t.Fatal("expected error when exceeding MaxCasMissingDigests")
	}
}
