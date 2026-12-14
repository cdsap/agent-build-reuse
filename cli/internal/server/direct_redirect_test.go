package server_test

import (
	"bytes"
	"errors"
	"io"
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

func (s *signedLocalStore) SignedUploadURL(key string, _ time.Duration) (string, error) {
	return s.redirectBaseURL + "/" + key + "?X-Goog-Signature=putdeadbeef", nil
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

func TestScopedServerDirectSignedUploadBypassesProxyAndStripsAuth(t *testing.T) {
	backing := store.NewLocalObjectStore(t.TempDir())
	var leakedAuth atomic.Bool
	var directPuts atomic.Int32

	mockGCS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			leakedAuth.Store(true)
		}
		key := r.URL.Path[1:]
		switch r.Method {
		case http.MethodPut:
			directPuts.Add(1)
			data, err := io.ReadAll(r.Body)
			if err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			if err := backing.PutObject(key, data, "application/octet-stream"); err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			data, err := backing.GetObject(key)
			if err != nil || data == nil {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer mockGCS.Close()

	repoID := "org/direct-upload-demo"
	srv := server.NewScopedServer(
		&signedLocalStore{LocalObjectStore: backing, redirectBaseURL: mockGCS.URL},
		[]server.ScopedToken{
			{Token: "prod-tok", Subject: "agent", RepositoryID: repoID, Namespace: "default", Roles: []string{server.RoleProducerWrite, server.RoleCIRead}},
			{Token: "read-tok", Subject: "ci", RepositoryID: repoID, Namespace: "default", Roles: []string{server.RoleCIRead}},
		},
		"sec",
	)
	srv.Logger = nil
	srv.DirectDownloadThresholdBytes = 2048

	abrSrv := httptest.NewServer(srv.Handler())
	defer abrSrv.Close()

	prodRemote, err := store.NewHttpRemoteCheckpointStore(abrSrv.URL, repoID, "default", "prod-tok", "sec")
	if err != nil {
		t.Fatal(err)
	}
	prodRemote.DirectUploadThresholdBytes = 2048

	// 1. Large payload >= 2 KiB negotiates signed upload URL and streams directly to mockGCS.
	large := bytes.Repeat([]byte("A"), 8192)
	ref, err := prodRemote.Put(large)
	if err != nil {
		t.Fatalf("direct signed Put failed: %v", err)
	}
	if directPuts.Load() != 1 || srv.Metrics.DirectUploadURLs.Load() != 1 {
		t.Fatalf("expected 1 direct signed PUT, got puts=%d urls=%d", directPuts.Load(), srv.Metrics.DirectUploadURLs.Load())
	}
	if leakedAuth.Load() {
		t.Fatal("SECURITY VIOLATION: Authorization header was leaked on direct signed GCS PUT!")
	}

	// 2. Re-uploading identical large payload hits server-side dedup (exists=true -> 0 extra PUTs).
	if _, err := prodRemote.Put(large); err != nil {
		t.Fatalf("dedup direct Put failed: %v", err)
	}
	if directPuts.Load() != 1 {
		t.Fatalf("expected dedup to skip second GCS PUT, got puts=%d", directPuts.Load())
	}

	// 3. PutStream also uses direct signed upload cleanly.
	streamPayload := bytes.Repeat([]byte("S"), 6144)
	streamDigest := model.SHA256Bytes(streamPayload)
	if _, err := prodRemote.PutStream(bytes.NewReader(streamPayload), streamDigest, int64(len(streamPayload))); err != nil {
		t.Fatalf("direct signed PutStream failed: %v", err)
	}
	if directPuts.Load() != 2 {
		t.Fatalf("expected 2 total direct PUTs after PutStream, got %d", directPuts.Load())
	}

	// 4. Read-only CI token cannot mint upload URLs (403 Forbidden -> ErrUnauthorized).
	readRemote, err := store.NewHttpRemoteCheckpointStore(abrSrv.URL, repoID, "default", "read-tok", "sec")
	if err != nil {
		t.Fatal(err)
	}
	readRemote.DirectUploadThresholdBytes = 1024
	if _, err := readRemote.Put(bytes.Repeat([]byte("X"), 4096)); !errors.Is(err, model.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized for CI_READ upload-url request, got: %v", err)
	}

	// 5. Download round-trip verifies SHA-256 of directly uploaded blobs.
	got, err := readRemote.Get(ref.Digest)
	if err != nil || !bytes.Equal(got, large) {
		t.Fatalf("failed reading back directly uploaded blob: err=%v", err)
	}
}

func TestRemotePutFallsBackCleanlyWhenServerDoesNotSupportSignedUpload(t *testing.T) {
	backing := store.NewLocalObjectStore(t.TempDir())
	repoID := "org/fallback-upload"
	srv := server.NewScopedServer(
		backing, // Plain LocalObjectStore does not implement SignedUploadURLObjectStore -> 501
		[]server.ScopedToken{
			{Token: "prod-tok", Subject: "agent", RepositoryID: repoID, Namespace: "default", Roles: []string{server.RoleProducerWrite, server.RoleCIRead}},
		},
		"sec",
	)
	srv.Logger = nil
	abrSrv := httptest.NewServer(srv.Handler())
	defer abrSrv.Close()

	remote, err := store.NewHttpRemoteCheckpointStore(abrSrv.URL, repoID, "default", "prod-tok", "sec")
	if err != nil {
		t.Fatal(err)
	}
	remote.DirectUploadThresholdBytes = 1024

	payload := bytes.Repeat([]byte("F"), 4096)
	ref, err := remote.Put(payload)
	if err != nil {
		t.Fatalf("fallback Put failed: %v", err)
	}
	got, err := remote.Get(ref.Digest)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("fallback Get mismatch: err=%v", err)
	}
}
