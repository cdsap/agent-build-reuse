package server_test

import (
	"bytes"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/server"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

func TestScopedServerCASBatchPutAndGetAuthPartialMissingAndCorruption(t *testing.T) {
	backingDir := t.TempDir()
	repoID := "org/batch-demo"
	srv := server.NewScopedServer(
		store.NewLocalObjectStore(backingDir),
		[]server.ScopedToken{
			{Token: "prod", Subject: "agent", RepositoryID: repoID, Namespace: "default", Roles: []string{server.RoleProducerWrite, server.RoleCIRead}},
			{Token: "ci", Subject: "ci", RepositoryID: repoID, Namespace: "default", Roles: []string{server.RoleCIRead}},
		},
		"sec",
	)
	srv.Logger = nil
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	prod, err := store.NewHttpRemoteCheckpointStore(ts.URL, repoID, "default", "prod", "sec")
	if err != nil {
		t.Fatal(err)
	}
	ci, err := store.NewHttpRemoteCheckpointStore(ts.URL, repoID, "default", "ci", "sec")
	if err != nil {
		t.Fatal(err)
	}

	b1 := bytes.Repeat([]byte("alpha-"), 500)
	b2 := bytes.Repeat([]byte("beta-"), 500)
	d1 := model.SHA256Bytes(b1)
	d2 := model.SHA256Bytes(b2)
	dMissing := model.SHA256Bytes([]byte("never-uploaded"))

	// 1. Read-only CI token is forbidden from batch-put (HTTP 403 -> ErrUnauthorized)
	if err := ci.PutBatch(map[string][]byte{d1: b1}); !errors.Is(err, model.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized for CI batch-put, got: %v", err)
	}

	// 2. Producer batch-put succeeds and populates metrics
	if err := prod.PutBatch(map[string][]byte{d1: b1, d2: b2}); err != nil {
		t.Fatalf("PutBatch failed: %v", err)
	}

	// 3. CI batch-get handles partial missing cleanly and verifies SHA-256
	got, err := ci.GetBatch([]string{d1, d2, dMissing})
	if err != nil {
		t.Fatalf("GetBatch failed: %v", err)
	}
	if len(got) != 2 || !bytes.Equal(got[d1], b1) || !bytes.Equal(got[d2], b2) {
		t.Fatalf("unexpected GetBatch result: keys=%d", len(got))
	}
	if _, ok := got[dMissing]; ok {
		t.Fatal("missing digest should not appear in GetBatch result")
	}

	snap := srv.Metrics.Snapshot()
	if snap.CasBatchPuts != 1 || snap.CasBatchGets != 1 || snap.BlobUploads != 2 || snap.BlobHits != 2 || snap.BlobMisses != 1 {
		t.Fatalf("unexpected batch metrics snapshot: %+v", snap)
	}

	// 4. Corrupt one stored blob and verify batch-get returns ErrCorruptedBlob (HTTP 422)
	hex1, _ := model.SHA256Hex(d1)
	p1 := filepath.Join(backingDir, "blobs", "sha256", hex1[:2], hex1)
	bad := append([]byte(nil), b1...)
	bad[0] ^= 0xFF
	if err := os.WriteFile(p1, bad, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ci.GetBatch([]string{d1, d2}); !errors.Is(err, model.ErrCorruptedBlob) {
		t.Fatalf("expected ErrCorruptedBlob on corrupted blob in batch-get, got: %v", err)
	}
}
