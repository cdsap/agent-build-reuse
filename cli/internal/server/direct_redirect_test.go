package server_test

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/server"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

type signedLocalStore struct {
	*store.LocalObjectStore
	redirectBaseURL string
}

func (s *signedLocalStore) ObjectSize(key string) (int64, bool, error) {
	b, err := s.GetObject(key)
	if err != nil || b == nil {
		return 0, false, err
	}
	return int64(len(b)), true, nil
}

func (s *signedLocalStore) SignedDownloadURL(key string, _ time.Duration) (string, error) {
	return s.redirectBaseURL + "/" + key + "?X-Goog-Signature=deadbeef", nil
}

func TestScopedServerDirectRedirectStripsAuthHeaderAndVerifiesSHA256(t *testing.T) {
	backing := store.NewLocalObjectStore(t.TempDir())
	var leakedAuth atomic.Bool
	var directHits atomic.Int32
	var corruptResponse atomic.Bool

	// Simulate separate-host GCS endpoint receiving redirected GETs.
	mockGCS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			leakedAuth.Store(true)
		}
		directHits.Add(1)
		key := r.URL.Path[1:]
		data, err := backing.GetObject(key)
		if err != nil || data == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if corruptResponse.Load() {
			bad := append([]byte(nil), data...)
			bad[0] ^= 0xFF
			data = bad
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	}))
	defer mockGCS.Close()

	repoID := "org/direct-demo"
	srv := server.NewScopedServer(
		&signedLocalStore{LocalObjectStore: backing, redirectBaseURL: mockGCS.URL},
		[]server.ScopedToken{
			{Token: "secret-bearer", Subject: "ci", RepositoryID: repoID, Namespace: "default", Roles: []string{server.RoleProducerWrite, server.RoleCIRead}},
		},
		"sec",
	)
	srv.Logger = nil
	srv.DirectDownloadThresholdBytes = 2048 // blobs >= 2 KiB redirect to GCS

	abrSrv := httptest.NewServer(srv.Handler())
	defer abrSrv.Close()

	remote, err := store.NewHttpRemoteCheckpointStore(abrSrv.URL, repoID, "default", "secret-bearer", "sec")
	if err != nil {
		t.Fatal(err)
	}

	small := []byte("tiny-blob-served-by-cloud-run")
	large := bytes.Repeat([]byte("L"), 4096)
	smallRef, err := remote.Put(small)
	if err != nil {
		t.Fatal(err)
	}
	largeRef, err := remote.Put(large)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Small blob (< 2 KiB): served directly by Cloud Run without 307 redirect.
	gotSmall, err := remote.Get(smallRef.Digest)
	if err != nil || !bytes.Equal(gotSmall, small) {
		t.Fatalf("small Get failed: err=%v", err)
	}
	if directHits.Load() != 0 || srv.Metrics.DirectRedirects.Load() != 0 {
		t.Fatalf("expected 0 direct redirects for small blob, got hits=%d redirects=%d", directHits.Load(), srv.Metrics.DirectRedirects.Load())
	}

	// 2. Large blob (>= 2 KiB): redirected (307) to mockGCS with Authorization header STRIPPED!
	gotLarge, err := remote.Get(largeRef.Digest)
	if err != nil || !bytes.Equal(gotLarge, large) {
		t.Fatalf("large redirected Get failed: err=%v", err)
	}
	if directHits.Load() != 1 || srv.Metrics.DirectRedirects.Load() != 1 {
		t.Fatalf("expected 1 direct redirect for large blob, got hits=%d redirects=%d", directHits.Load(), srv.Metrics.DirectRedirects.Load())
	}
	if leakedAuth.Load() {
		t.Fatal("SECURITY VIOLATION: Authorization header was leaked on cross-host 307 redirect!")
	}

	// 3. Corrupted payload served by GCS redirect target is caught client-side via SHA-256!
	corruptResponse.Store(true)
	if _, err := remote.Get(largeRef.Digest); !errors.Is(err, model.ErrCorruptedBlob) {
		t.Fatalf("expected ErrCorruptedBlob on corrupted direct-redirect payload, got: %v", err)
	}
}
