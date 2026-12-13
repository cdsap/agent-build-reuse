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

func TestScopedServerStreamingBlobSpoolPutGetAndCorruptionDetection(t *testing.T) {
	backingDir := t.TempDir()
	objStore := store.NewLocalObjectStore(backingDir)
	repoID := "org/stream-demo"

	srv := server.NewScopedServer(
		objStore,
		[]server.ScopedToken{
			{
				Token:        "prod-tok",
				Subject:      "agent",
				RepositoryID: repoID,
				Namespace:    "default",
				Roles:        []string{server.RoleProducerWrite, server.RoleCIRead},
			},
		},
		"secret",
	)
	srv.Logger = nil
	// Force temp-file streaming path for any blob > 1 KiB.
	srv.BlobSpoolThresholdBytes = 1024

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	remote, err := store.NewHttpRemoteCheckpointStore(ts.URL, repoID, "default", "prod-tok", "secret")
	if err != nil {
		t.Fatal(err)
	}

	payload := bytes.Repeat([]byte("0123456789abcdef"), 4096) // 64 KiB > 1 KiB threshold
	digest := model.SHA256Bytes(payload)

	// 1. Streaming PUT via PutStream
	ref, err := remote.PutStream(bytes.NewReader(payload), digest, int64(len(payload)))
	if err != nil {
		t.Fatalf("PutStream failed: %v", err)
	}
	if ref.Digest != digest || ref.SizeBytes != int64(len(payload)) {
		t.Fatalf("unexpected ref: %+v", ref)
	}

	// 2. Idempotent duplicate streaming PUT succeeds
	if _, err := remote.PutStream(bytes.NewReader(payload), digest, int64(len(payload))); err != nil {
		t.Fatalf("duplicate PutStream should be idempotent, got: %v", err)
	}

	// 3. Streaming GET returns exact payload
	got, err := remote.Get(digest)
	if err != nil {
		t.Fatalf("Get failed: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("payload mismatch: got %d bytes, want %d bytes", len(got), len(payload))
	}

	// 4. Digest mismatch on streaming PUT rejected with error before storing
	badDigest := model.SHA256Bytes([]byte("wrong-content"))
	if _, err := remote.PutStream(bytes.NewReader(payload), badDigest, int64(len(payload))); err == nil {
		t.Fatal("expected error for mismatched digest on PutStream")
	}

	// 5. Corrupt backing file on disk and verify streaming GET detects corruption (HTTP 422 -> ErrCorruptedBlob)
	hexPart, _ := model.SHA256Hex(digest)
	backingPath := filepath.Join(backingDir, "blobs", "sha256", hexPart[:2], hexPart)
	corrupted := append([]byte(nil), payload...)
	corrupted[0] ^= 0xFF
	if err := os.WriteFile(backingPath, corrupted, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := remote.Get(digest); !errors.Is(err, model.ErrCorruptedBlob) {
		t.Fatalf("expected ErrCorruptedBlob on corrupted spooled blob, got: %v", err)
	}
}
