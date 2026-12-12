package store

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

func TestLocalObjectStoreOperationsAndPathSafety(t *testing.T) {
	osStore := NewLocalObjectStore(t.TempDir())

	if _, err := osStore.GetObject("../escape"); !errors.Is(err, model.ErrInvalidID) {
		t.Fatalf("expected ErrInvalidID on traversal, got %v", err)
	}
	if err := osStore.PutObjectIfAbsent("a/b.txt", []byte("v1"), "text/plain"); err != nil {
		t.Fatalf("PutObjectIfAbsent failed: %v", err)
	}
	// Identical content is idempotent
	if err := osStore.PutObjectIfAbsent("a/b.txt", []byte("v1"), "text/plain"); err != nil {
		t.Fatalf("idempotent PutObjectIfAbsent failed: %v", err)
	}
	// Different content -> ErrConflict
	if err := osStore.PutObjectIfAbsent("a/b.txt", []byte("v2"), "text/plain"); !errors.Is(err, model.ErrConflict) {
		t.Fatalf("expected ErrConflict, got %v", err)
	}
	// PutObject overwrites atomically
	if err := osStore.PutObject("a/b.txt", []byte("v2"), "text/plain"); err != nil {
		t.Fatalf("PutObject failed: %v", err)
	}
	ok, err := osStore.ExistsObject("a/b.txt")
	if err != nil || !ok {
		t.Fatalf("ExistsObject = %v %v", ok, err)
	}
	data, err := osStore.GetObject("a/b.txt")
	if err != nil || string(data) != "v2" {
		t.Fatalf("GetObject = %q %v", string(data), err)
	}
}

func TestMetadataTokenProviderCachingAndStaticEnv(t *testing.T) {
	var hits atomic.Int32
	metaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Metadata-Flavor") != "Google" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"meta-tok-123","expires_in":3600}`))
	}))
	defer metaSrv.Close()

	provider := &MetadataTokenProvider{
		MetadataURL: metaSrv.URL,
		StaticEnv:   "ABR_TEST_GCP_TOKEN",
		Client:      metaSrv.Client(),
	}

	// First call fetches from metadata server; second call hits cache
	tok1, err := provider.AccessToken()
	if err != nil || tok1 != "meta-tok-123" {
		t.Fatalf("AccessToken 1 = %q %v", tok1, err)
	}
	tok2, err := provider.AccessToken()
	if err != nil || tok2 != "meta-tok-123" {
		t.Fatalf("AccessToken 2 = %q %v", tok2, err)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected 1 metadata HTTP fetch due to TTL caching, got %d", hits.Load())
	}

	// Static env takes precedence when set
	t.Setenv("ABR_TEST_GCP_TOKEN", "static-local-tok")
	tok3, err := provider.AccessToken()
	if err != nil || tok3 != "static-local-tok" {
		t.Fatalf("static env token = %q %v", tok3, err)
	}
}

type staticTokenProvider string

func (s staticTokenProvider) AccessToken() (string, error) { return string(s), nil }

func TestGCSObjectStoreAgainstMockGCSAPI(t *testing.T) {
	var mu sync.Mutex
	objects := map[string][]byte{}

	fakeGCS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fake-gcs-tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mu.Lock()
		defer mu.Unlock()

		// Upload endpoint: POST /upload/storage/v1/b/<bucket>/o?uploadType=media&name=<key>[&ifGenerationMatch=0]
		if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/upload/storage/v1/b/test-bucket/o") {
			name := r.URL.Query().Get("name")
			if r.URL.Query().Get("ifGenerationMatch") == "0" {
				if _, exists := objects[name]; exists {
					w.WriteHeader(http.StatusPreconditionFailed)
					return
				}
			}
			body, _ := io.ReadAll(r.Body)
			objects[name] = body
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"name":"` + name + `"}`))
			return
		}

		// Read / Exists endpoint: GET /storage/v1/b/<bucket>/o/<escaped-name>
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/storage/v1/b/test-bucket/o/") {
			rawName := strings.TrimPrefix(r.URL.EscapedPath(), "/storage/v1/b/test-bucket/o/")
			name, _ := url.PathUnescape(rawName)
			data, exists := objects[name]
			if !exists {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if r.URL.Query().Get("alt") == "media" {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(data)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"name":"` + name + `"}`))
			return
		}

		w.WriteHeader(http.StatusBadRequest)
	}))
	defer fakeGCS.Close()

	gcs := NewGCSObjectStore("gs://test-bucket/", "/abr-prefix/")
	gcs.BaseURL = fakeGCS.URL
	gcs.TokenProvider = staticTokenProvider("fake-gcs-tok")
	gcs.Client = fakeGCS.Client()

	// Missing object -> Exists=false, Get=nil
	if exists, err := gcs.ExistsObject("blobs/k1"); err != nil || exists {
		t.Fatalf("expected missing object, got exists=%v err=%v", exists, err)
	}
	if data, err := gcs.GetObject("blobs/k1"); err != nil || data != nil {
		t.Fatalf("expected nil on missing object, got %v %v", data, err)
	}

	// PutObjectIfAbsent creates object under prefix
	if err := gcs.PutObjectIfAbsent("blobs/k1", []byte("hello-gcs"), "application/octet-stream"); err != nil {
		t.Fatalf("PutObjectIfAbsent failed: %v", err)
	}
	if exists, err := gcs.ExistsObject("blobs/k1"); err != nil || !exists {
		t.Fatalf("ExistsObject after put = %v %v", exists, err)
	}
	if got, err := gcs.GetObject("blobs/k1"); err != nil || !bytes.Equal(got, []byte("hello-gcs")) {
		t.Fatalf("GetObject = %q %v", string(got), err)
	}

	// 412 with identical content -> idempotent nil
	if err := gcs.PutObjectIfAbsent("blobs/k1", []byte("hello-gcs"), "application/octet-stream"); err != nil {
		t.Fatalf("idempotent PutObjectIfAbsent on 412 failed: %v", err)
	}
	// 412 with different content -> ErrConflict
	if err := gcs.PutObjectIfAbsent("blobs/k1", []byte("different"), "application/octet-stream"); !errors.Is(err, model.ErrConflict) {
		t.Fatalf("expected ErrConflict on 412 with different bytes, got %v", err)
	}
	// Unconditional PutObject overwrites
	if err := gcs.PutObject("blobs/k1", []byte("overwritten"), "application/octet-stream"); err != nil {
		t.Fatalf("PutObject overwrite failed: %v", err)
	}
	if got, err := gcs.GetObject("blobs/k1"); err != nil || string(got) != "overwritten" {
		t.Fatalf("GetObject after overwrite = %q %v", string(got), err)
	}

	// Unauthorized token -> ErrStorage
	gcs.TokenProvider = staticTokenProvider("wrong-tok")
	if _, err := gcs.GetObject("blobs/k1"); !errors.Is(err, model.ErrStorage) {
		t.Fatalf("expected ErrStorage on 401 from GCS, got %v", err)
	}
}
