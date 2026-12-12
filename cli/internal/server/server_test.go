package server

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

type staticTokenProvider string

func (s staticTokenProvider) AccessToken() (string, error) { return string(s), nil }

// newMockGCSServer simulates the Google Cloud Storage JSON API endpoints used by GCSObjectStore.
func newMockGCSServer() (*httptest.Server, map[string][]byte, *sync.Mutex) {
	var mu sync.Mutex
	objects := map[string][]byte{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fake-gcp-adc-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		// Upload: POST /upload/storage/v1/b/{bucket}/o?uploadType=media&name={obj}[&ifGenerationMatch=0]
		if strings.HasPrefix(r.URL.Path, "/upload/storage/v1/b/") && r.Method == http.MethodPost {
			name := r.URL.Query().Get("name")
			ifZero := r.URL.Query().Get("ifGenerationMatch") == "0"
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			defer mu.Unlock()
			if ifZero {
				if _, exists := objects[name]; exists {
					w.WriteHeader(http.StatusPreconditionFailed)
					return
				}
			}
			objects[name] = body
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"name":"` + name + `"}`))
			return
		}
		// Download / Metadata: GET /storage/v1/b/{bucket}/o/{escapedName}
		if strings.HasPrefix(r.URL.Path, "/storage/v1/b/") && r.Method == http.MethodGet {
			idx := strings.Index(r.URL.Path, "/o/")
			if idx < 0 {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			escaped := r.URL.Path[idx+3:]
			if raw := r.URL.RawPath; raw != "" {
				if rIdx := strings.Index(raw, "/o/"); rIdx >= 0 {
					escaped = raw[rIdx+3:]
				}
			}
			name, _ := url.PathUnescape(escaped)
			mu.Lock()
			data, ok := objects[name]
			mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if r.URL.Query().Get("alt") == "media" {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(data)
			} else {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"name":"` + name + `"}`))
			}
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	return srv, objects, &mu
}

func TestScopedServerBackedByGCSCheckpointsCasAndGradleCache(t *testing.T) {
	gcsHTTP, gcsObjects, mu := newMockGCSServer()
	defer gcsHTTP.Close()

	gcsStore := store.NewGCSObjectStore("my-ephemeral-bucket", "abr-v1")
	gcsStore.BaseURL = gcsHTTP.URL
	gcsStore.TokenProvider = staticTokenProvider("fake-gcp-adc-token")

	repoID := "cdsap/gcp-demo"
	signingSecret := "gcp-hmac-secret"
	tokens := []ScopedToken{
		{Token: "prod-tok", Subject: "remote-agent", RepositoryID: repoID, Namespace: "default", Roles: []string{RoleProducerWrite, RolePromoterBind, RoleCIRead}},
		{Token: "ci-tok", Subject: "github-actions", RepositoryID: repoID, Namespace: "default", Roles: []string{RoleCIRead}},
	}

	abrServer := NewScopedServer(gcsStore, tokens, signingSecret)
	abrServer.Logger = nil
	httpSrv := httptest.NewServer(abrServer.Handler())
	defer httpSrv.Close()

	// 1. Healthz works without auth
	resp, err := http.Get(httpSrv.URL + "/healthz")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("expected 200 /healthz, got err=%v status=%v", err, resp)
	}
	_ = resp.Body.Close()

	// 2. Scoped remote checkpoint client (producer & CI) against GCS-backed Cloud Run server
	prodClient, _ := store.NewHttpRemoteCheckpointStore(httpSrv.URL, repoID, "default", "prod-tok", signingSecret)
	ciClient, _ := store.NewHttpRemoteCheckpointStore(httpSrv.URL, repoID, "default", "ci-tok", signingSecret)

	// CI cannot upload blobs (403)
	if _, err := ciClient.Put([]byte("poison")); !errors.Is(err, model.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized for CI PUT, got %v", err)
	}

	// Complete-before-publish (412) when referenced blob is missing
	missingDigest := model.SHA256String("not-uploaded-yet")
	treeSHA := strings.Repeat("a", 40)
	commitSHA := strings.Repeat("b", 40)
	cpIncomplete := model.Checkpoint{
		SchemaVersion:         1,
		CheckpointID:          "cp-gcp-1",
		RepositoryID:          repoID,
		Namespace:             "default",
		SourceState:           model.SourceState{SchemaVersion: 1, GitTreeSHA: model.StrPtr(treeSHA), ExternalInputsDigest: model.SHA256String(""), ExternalInputKeys: []string{}, UntrackedPolicy: "EXCLUDE"},
		SelectedInvocationIDs: []string{"inv-1"},
		RequestedTaskCoverage: []string{":app:assemble"},
		CacheEntries:          []model.CacheEntry{},
		StateArtifacts: []model.StateArtifact{{
			SchemaVersion: 1,
			Kind:          "OUTPUT_ARCHIVE",
			Profile:       "outputs-only",
			LogicalPath:   "app/build/libs",
			BlobDigest:    missingDigest,
			SizeBytes:     12,
			Compatibility: model.CompatibilityRequirements{GradleVersion: "9.7.1", JavaMajorVersion: "21", JavaVendor: "Temurin", OSFamily: "linux", OSArch: "amd64", PluginVersions: map[string]string{}},
		}},
		TrustPolicy: model.TrustPolicy{ProducerType: "trusted-agent", ProducerIdentity: "remote-agent"},
		CreatedAt:   time.Now().UTC().Format(time.RFC3339Nano),
	}
	if _, err := prodClient.PublishCheckpoint(cpIncomplete); !errors.Is(err, model.ErrIncomplete) {
		t.Fatalf("expected ErrIncomplete (412) when blob missing, got %v", err)
	}

	// Upload blob, check batched CAS missing, publish signed checkpoint, bind commit
	blobRef, err := prodClient.Put([]byte("zip-archive-payload"))
	if err != nil {
		t.Fatalf("producer PUT failed: %v", err)
	}
	missingMap, err := prodClient.FindMissing([]string{blobRef.Digest, missingDigest})
	if err != nil || missingMap[blobRef.Digest] || !missingMap[missingDigest] {
		t.Fatalf("unexpected FindMissing result: %v (err=%v)", missingMap, err)
	}

	cpIncomplete.StateArtifacts[0].BlobDigest = blobRef.Digest
	cpIncomplete.StateArtifacts[0].SizeBytes = blobRef.SizeBytes
	cpDigest, err := prodClient.PublishCheckpoint(cpIncomplete)
	if err != nil {
		t.Fatalf("publish checkpoint failed: %v", err)
	}

	_, err = prodClient.BindCommit(model.CommitBinding{
		SchemaVersion:    1,
		RepositoryID:     repoID,
		Namespace:        "default",
		CommitSHA:        commitSHA,
		TreeSHA:          treeSHA,
		CheckpointID:     "cp-gcp-1",
		CheckpointDigest: cpDigest,
		Revision:         1,
		PublishedAt:      time.Now().UTC().Format(time.RFC3339Nano),
	}, nil)
	if err != nil {
		t.Fatalf("bind commit failed: %v", err)
	}

	// CI reads binding, verifies HMAC signature, and downloads blob from GCS-backed server
	gotBind, err := ciClient.FindByCommit(repoID, "default", commitSHA)
	if err != nil || gotBind == nil || gotBind.CheckpointID != "cp-gcp-1" {
		t.Fatalf("CI FindByCommit failed: %+v err=%v", gotBind, err)
	}
	gotCP, err := ciClient.ReadCheckpoint(repoID, "default", gotBind.CheckpointID)
	if err != nil || gotCP == nil {
		t.Fatalf("CI ReadCheckpoint failed: %v", err)
	}
	gotBytes, err := ciClient.Get(blobRef.Digest)
	if err != nil || string(gotBytes) != "zip-archive-payload" {
		t.Fatalf("CI blob GET mismatch: %q err=%v", string(gotBytes), err)
	}

	// 3. Native Gradle HTTP Build Cache endpoint (/cache/{key}) enforces producer write vs CI read-only
	reqPutCI, _ := http.NewRequest(http.MethodPut, httpSrv.URL+"/cache/gradleKey123", bytes.NewReader([]byte("cache-tar")))
	reqPutCI.Header.Set("Authorization", "Bearer ci-tok")
	respCI, _ := http.DefaultClient.Do(reqPutCI)
	if respCI.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for CI Gradle cache PUT, got %d", respCI.StatusCode)
	}
	_ = respCI.Body.Close()

	reqPutProd, _ := http.NewRequest(http.MethodPut, httpSrv.URL+"/cache/gradleKey123", bytes.NewReader([]byte("cache-tar")))
	reqPutProd.Header.Set("Authorization", "Bearer prod-tok")
	respProd, _ := http.DefaultClient.Do(reqPutProd)
	if respProd.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 for producer Gradle cache PUT, got %d", respProd.StatusCode)
	}
	_ = respProd.Body.Close()

	reqGetCI, _ := http.NewRequest(http.MethodGet, httpSrv.URL+"/cache/gradleKey123", nil)
	reqGetCI.Header.Set("Authorization", "Bearer ci-tok")
	respGetCI, _ := http.DefaultClient.Do(reqGetCI)
	gotCache, _ := io.ReadAll(respGetCI.Body)
	_ = respGetCI.Body.Close()
	if respGetCI.StatusCode != http.StatusOK || string(gotCache) != "cache-tar" {
		t.Fatalf("expected 200 cache-tar, got %d %q", respGetCI.StatusCode, string(gotCache))
	}

	// Verify objects actually landed in the mock GCS bucket under abr-v1/
	mu.Lock()
	objCount := len(gcsObjects)
	mu.Unlock()
	if objCount < 5 {
		t.Fatalf("expected blobs, manifest, sig, bindings & gradle-cache stored in GCS, got %d objects", objCount)
	}
}

func TestServerFixesSignatureConflictAuditCapAndGradleBasicAuth(t *testing.T) {
	tmp := t.TempDir()
	repoID := "cdsap/abr21-fixes"
	secret := "abr21-secret"
	tokens := []ScopedToken{
		{Token: "prod-tok", Subject: "producer", RepositoryID: repoID, Namespace: "default", Roles: []string{RoleProducerWrite, RolePromoterBind, RoleCIRead}},
		{Token: "ci-tok", Subject: "ci", RepositoryID: repoID, Namespace: "default", Roles: []string{RoleCIRead}},
	}
	srv := NewScopedServer(store.NewLocalObjectStore(tmp), tokens, secret)
	srv.Logger = nil
	srv.MaxAuditEntries = 3
	httpSrv := httptest.NewServer(srv.Handler())
	defer httpSrv.Close()

	// 1. Gradle HttpBuildCache Basic Auth works (username ignored, password == scoped token)
	reqBasicPut, _ := http.NewRequest(http.MethodPut, httpSrv.URL+"/cache/basicKey1", bytes.NewReader([]byte("gradle-bytes")))
	reqBasicPut.SetBasicAuth("abr", "prod-tok")
	resp, err := http.DefaultClient.Do(reqBasicPut)
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 for producer Basic Auth PUT, got err=%v status=%v", err, resp)
	}
	_ = resp.Body.Close()

	reqBasicCIPut, _ := http.NewRequest(http.MethodPut, httpSrv.URL+"/cache/basicKey2", bytes.NewReader([]byte("poison")))
	reqBasicCIPut.SetBasicAuth("abr", "ci-tok")
	resp, _ = http.DefaultClient.Do(reqBasicCIPut)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for CI Basic Auth PUT, got %d", resp.StatusCode)
	}
	_ = resp.Body.Close()

	reqBasicCIGet, _ := http.NewRequest(http.MethodGet, httpSrv.URL+"/cache/basicKey1", nil)
	reqBasicCIGet.SetBasicAuth("abr", "ci-tok")
	resp, _ = http.DefaultClient.Do(reqBasicCIGet)
	got, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(got) != "gradle-bytes" {
		t.Fatalf("expected 200 gradle-bytes via Basic Auth GET, got %d %q", resp.StatusCode, string(got))
	}

	// 2. Conflicting checkpoint PUT returns 409 and MUST NOT overwrite original valid signature!
	prodClient, _ := store.NewHttpRemoteCheckpointStore(httpSrv.URL, repoID, "default", "prod-tok", secret)
	ciClient, _ := store.NewHttpRemoteCheckpointStore(httpSrv.URL, repoID, "default", "ci-tok", secret)
	treeA := strings.Repeat("a", 40)
	treeB := strings.Repeat("b", 40)
	cpOrig := model.Checkpoint{
		SchemaVersion:         1,
		CheckpointID:          "cp-immut-1",
		RepositoryID:          repoID,
		Namespace:             "default",
		SourceState:           model.SourceState{SchemaVersion: 1, GitTreeSHA: model.StrPtr(treeA), ExternalInputsDigest: model.SHA256String(""), ExternalInputKeys: []string{}, UntrackedPolicy: "EXCLUDE"},
		SelectedInvocationIDs: []string{"inv-1"},
		RequestedTaskCoverage: []string{":app:assemble"},
		CacheEntries:          []model.CacheEntry{},
		StateArtifacts:        []model.StateArtifact{},
		TrustPolicy:           model.TrustPolicy{ProducerType: "trusted-agent", ProducerIdentity: "producer"},
		CreatedAt:             "2026-01-01T00:00:00Z",
	}
	if _, err := prodClient.PublishCheckpoint(cpOrig); err != nil {
		t.Fatalf("original publish failed: %v", err)
	}
	cpConflict := cpOrig
	cpConflict.SourceState.GitTreeSHA = model.StrPtr(treeB)
	if _, err := prodClient.PublishCheckpoint(cpConflict); !errors.Is(err, model.ErrConflict) {
		t.Fatalf("expected ErrConflict (409), got %v", err)
	}
	// Original checkpoint signature must still verify cleanly!
	verified, err := ciClient.ReadCheckpoint(repoID, "default", "cp-immut-1")
	if err != nil || verified == nil || *verified.SourceState.GitTreeSHA != treeA {
		t.Fatalf("original checkpoint signature corrupted after 409 conflict: cp=%+v err=%v", verified, err)
	}

	// 3. Audit log stays strictly bounded to MaxAuditEntries (3)
	if n := len(srv.AuditLogSnapshot()); n > 3 {
		t.Fatalf("expected bounded audit log <= 3 entries, got %d", n)
	}
}
