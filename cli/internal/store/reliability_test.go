package store_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/server"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

func TestRemoteStoreRetriesTransient503OnPutGetAndFindMissing(t *testing.T) {
	repoID := "org/retry-demo"
	srv := server.NewScopedServer(
		store.NewLocalObjectStore(t.TempDir()),
		[]server.ScopedToken{
			{Token: "tok", Subject: "agent", RepositoryID: repoID, Namespace: "default", Roles: []string{server.RoleProducerWrite, server.RoleCIRead}},
		},
		"sec",
	)
	srv.Logger = nil
	handler := srv.Handler()

	var attempts atomic.Int32
	flaky := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		// Fail first 2 PUT attempts and first GET attempt with HTTP 503.
		if (r.Method == http.MethodPut && n <= 2) || (r.Method == http.MethodGet && n == 4) {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("transient 503"))
			return
		}
		handler.ServeHTTP(w, r)
	}))
	defer flaky.Close()

	remote, err := store.NewHttpRemoteCheckpointStore(flaky.URL, repoID, "default", "tok", "sec")
	if err != nil {
		t.Fatal(err)
	}
	remote.RetryBaseDelay = 2 * time.Millisecond

	data := []byte("resilient-payload")
	ref, err := remote.Put(data)
	if err != nil {
		t.Fatalf("Put should have succeeded after transient 503 retries: %v", err)
	}
	got, err := remote.Get(ref.Digest)
	if err != nil {
		t.Fatalf("Get should have succeeded after transient 503 retry: %v", err)
	}
	if string(got) != string(data) {
		t.Fatalf("got %q want %q", string(got), string(data))
	}
	if attempts.Load() < 5 {
		t.Fatalf("expected at least 5 total HTTP attempts including retries, got %d", attempts.Load())
	}
}

func TestRemoteStoreChunkedFindMissingMergesAllChunks(t *testing.T) {
	repoID := "org/chunk-demo"
	srv := server.NewScopedServer(
		store.NewLocalObjectStore(t.TempDir()),
		[]server.ScopedToken{
			{Token: "tok", Subject: "agent", RepositoryID: repoID, Namespace: "default", Roles: []string{server.RoleProducerWrite, server.RoleCIRead}},
		},
		"sec",
	)
	srv.Logger = nil
	handler := srv.Handler()

	var missingPosts atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			missingPosts.Add(1)
		}
		handler.ServeHTTP(w, r)
	}))
	defer ts.Close()

	remote, err := store.NewHttpRemoteCheckpointStore(ts.URL, repoID, "default", "tok", "sec")
	if err != nil {
		t.Fatal(err)
	}
	remote.CasMissingChunkSize = 10

	var all []string
	present := map[string]bool{}
	for i := 0; i < 35; i++ {
		payload := []byte(fmt.Sprintf("blob-%03d", i))
		d := model.SHA256Bytes(payload)
		all = append(all, d)
		if i%2 == 0 {
			if _, err := remote.Put(payload); err != nil {
				t.Fatal(err)
			}
			present[d] = true
		}
	}

	missing, err := remote.FindMissing(all)
	if err != nil {
		t.Fatalf("chunked FindMissing failed: %v", err)
	}
	if missingPosts.Load() != 4 {
		t.Fatalf("expected 4 chunked POST /cas/missing calls for 35 digests (chunk=10), got %d", missingPosts.Load())
	}
	for _, d := range all {
		if present[d] && missing[d] {
			t.Fatalf("digest %s was uploaded but reported missing", d)
		}
		if !present[d] && !missing[d] {
			t.Fatalf("digest %s was not uploaded but not reported missing", d)
		}
	}
}
