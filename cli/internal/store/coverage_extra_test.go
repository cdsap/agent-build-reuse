package store

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

type testStaticTokenProvider string

func (t testStaticTokenProvider) AccessToken() (string, error) { return string(t), nil }

func TestIAMCredentialsBlobSignerAndGCSSignedURLs(t *testing.T) {
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	localSigner := &RSAPrivateKeyBlobSigner{Email: "abr-srv@proj.iam.gserviceaccount.com", Key: priv}

	mockIAM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-access-tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var req struct {
			Payload string `json:"payload"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		raw, err := base64.StdEncoding.DecodeString(req.Payload)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		sig, err := localSigner.SignBytes(raw)
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{
			"signedBlob": base64.StdEncoding.EncodeToString(sig),
		})
	}))
	defer mockIAM.Close()

	tp := testStaticTokenProvider("test-access-tok")
	iamSigner := NewIAMCredentialsBlobSigner("abr-srv@proj.iam.gserviceaccount.com", tp)
	iamSigner.BaseURL = mockIAM.URL
	iamSigner.Client = mockIAM.Client()
	if iamSigner.ServiceAccountEmail() != "abr-srv@proj.iam.gserviceaccount.com" {
		t.Fatalf("unexpected email: %s", iamSigner.ServiceAccountEmail())
	}

	// Empty email rejected
	emptySigner := NewIAMCredentialsBlobSigner("", tp)
	if _, err := emptySigner.SignBytes([]byte("x")); err == nil {
		t.Fatal("expected error for empty service account email")
	}

	gcs := NewGCSObjectStore("my-bucket", "abr-v1")
	gcs.TokenProvider = tp
	gcs.Signer = iamSigner

	getURL, err := gcs.SignedDownloadURL("blobs/sha256/aa/aabb", 5*time.Minute)
	if err != nil || !strings.Contains(getURL, "X-Goog-Signature=") || !strings.Contains(getURL, "my-bucket/abr-v1/blobs/sha256/aa/aabb") {
		t.Fatalf("SignedDownloadURL failed: %q err=%v", getURL, err)
	}
	putURL, err := gcs.SignedUploadURL("blobs/sha256/aa/aabb", 5*time.Minute)
	if err != nil || !strings.Contains(putURL, "X-Goog-Signature=") || putURL == getURL {
		t.Fatalf("SignedUploadURL failed or collided with GET: %q err=%v", putURL, err)
	}

	// Unconfigured signer returns error
	gcsNoSigner := NewGCSObjectStore("my-bucket", "abr-v1")
	if _, err := gcsNoSigner.SignedDownloadURL("k", time.Minute); err == nil {
		t.Fatal("expected error when signer is nil")
	}
	if _, err := gcsNoSigner.SignedUploadURL("k", time.Minute); err == nil {
		t.Fatal("expected error when signer is nil")
	}
}

func TestGCSObjectSizeAndStreamingPutGet(t *testing.T) {
	stored := map[string][]byte{}
	mockGCS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/upload/storage/v1/"):
			name := r.URL.Query().Get("name")
			if r.URL.Query().Get("ifGenerationMatch") == "0" {
				if _, exists := stored[name]; exists {
					w.WriteHeader(http.StatusPreconditionFailed)
					return
				}
			}
			b, _ := io.ReadAll(r.Body)
			stored[name] = b
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && r.URL.Query().Get("fields") == "size":
			parts := strings.Split(r.URL.Path, "/o/")
			name := parts[1]
			b, ok := stored[name]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"size": string(rune('0' + len(b)))})
		case r.Method == http.MethodGet && r.URL.Query().Get("alt") == "media":
			parts := strings.Split(r.URL.Path, "/o/")
			name := parts[1]
			b, ok := stored[name]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(b)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockGCS.Close()

	gcs := NewGCSObjectStore("bkt", "")
	gcs.BaseURL = mockGCS.URL
	gcs.Client = mockGCS.Client()
	gcs.TokenProvider = testStaticTokenProvider("tok")

	data := []byte("hello")
	if err := gcs.PutObjectIfAbsentStream("obj1", bytes.NewReader(data), int64(len(data)), ""); err != nil {
		t.Fatalf("PutObjectIfAbsentStream failed: %v", err)
	}
	// Second PutObjectIfAbsentStream hits 412 -> ErrConflict
	if err := gcs.PutObjectIfAbsentStream("obj1", bytes.NewReader(data), int64(len(data)), ""); !errors.Is(err, model.ErrConflict) {
		t.Fatalf("expected ErrConflict on duplicate PutObjectIfAbsentStream, got %v", err)
	}

	sz, exists, err := gcs.ObjectSize("obj1")
	if err != nil || !exists || sz != 5 {
		t.Fatalf("ObjectSize mismatch: sz=%d exists=%v err=%v", sz, exists, err)
	}
	if _, exists, err := gcs.ObjectSize("missing"); err != nil || exists {
		t.Fatalf("expected missing ObjectSize=(0,false,nil), got exists=%v err=%v", exists, err)
	}

	rc, _, err := gcs.GetObjectStream("obj1")
	if err != nil || rc == nil {
		t.Fatalf("GetObjectStream failed: %v", err)
	}
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	if !bytes.Equal(got, data) {
		t.Fatalf("GetObjectStream mismatch: %q", string(got))
	}
	if rcMiss, _, err := gcs.GetObjectStream("missing"); err != nil || rcMiss != nil {
		t.Fatalf("expected nil stream for missing object, got rc=%v err=%v", rcMiss, err)
	}
}

func TestCachingBlobStoreWriteExistsFindMissingAndPutBatch(t *testing.T) {
	upstream := NewLocalFileStore(t.TempDir())
	cacheDir := t.TempDir()
	cbs := NewCachingBlobStore(upstream, cacheDir, 1024*1024)

	d1Payload := []byte("blob-one")
	ref1, err := cbs.Put(d1Payload)
	if err != nil {
		t.Fatalf("CachingBlobStore.Put failed: %v", err)
	}
	exists, err := cbs.Exists(ref1.Digest)
	if err != nil || !exists {
		t.Fatalf("CachingBlobStore.Exists failed: exists=%v err=%v", exists, err)
	}

	d2Payload := []byte("blob-two")
	d2 := model.SHA256Bytes(d2Payload)
	missing, err := cbs.FindMissing([]string{ref1.Digest, d2})
	if err != nil || missing[ref1.Digest] || !missing[d2] {
		t.Fatalf("unexpected FindMissing result: %v err=%v", missing, err)
	}

	if err := cbs.PutBatch(map[string][]byte{d2: d2Payload}); err != nil {
		t.Fatalf("CachingBlobStore.PutBatch failed: %v", err)
	}
	got2, err := cbs.Get(d2)
	if err != nil || !bytes.Equal(got2, d2Payload) {
		t.Fatalf("CachingBlobStore.Get after PutBatch mismatch: %q err=%v", string(got2), err)
	}
}

func TestHttpRemoteGetStreamCheckpointDigestAndFindByTree(t *testing.T) {
	payload := []byte("streamed-blob-content")
	digest := model.SHA256Bytes(payload)
	hexPart, _ := model.SHA256Hex(digest)

	binding := model.CommitBinding{
		SchemaVersion:    model.SchemaVersionV1,
		RepositoryID:     "org/repo",
		Namespace:        "default",
		CommitSHA:        strings.Repeat("a", 40),
		TreeSHA:          strings.Repeat("b", 40),
		CheckpointID:     "cp-1234",
		CheckpointDigest: digest,
		Revision:         1,
		PublishedAt:      "2026-01-01T00:00:00Z",
	}
	bindingBytes, _ := model.CanonicalMarshal(binding)

	cp := model.Checkpoint{
		SchemaVersion: model.SchemaVersionV1,
		CheckpointID:  "cp-1234",
		RepositoryID:  "org/repo",
		Namespace:     "default",
		CreatedAt:     "2026-01-01T00:00:00Z",
	}
	cpBytes, _ := model.CanonicalMarshal(cp)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/blobs/sha256/"+hexPart):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(payload)
		case strings.Contains(r.URL.Path, "/blobs/sha256/"+strings.Repeat("0", 64)):
			w.WriteHeader(http.StatusNotFound)
		case strings.Contains(r.URL.Path, "/blobs/sha256/"+strings.Repeat("1", 64)):
			w.WriteHeader(http.StatusUnprocessableEntity)
		case strings.Contains(r.URL.Path, "/blobs/sha256/"+strings.Repeat("2", 64)):
			w.WriteHeader(http.StatusForbidden)
		case strings.Contains(r.URL.Path, "/checkpoints/cp-1234"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(cpBytes)
		case strings.Contains(r.URL.Path, "/bindings/trees/"+strings.Repeat("b", 40)):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(bindingBytes)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	remote, err := NewHttpRemoteCheckpointStore(srv.URL, "org/repo", "default", "tok", "")
	if err != nil {
		t.Fatal(err)
	}

	rc, err := remote.GetStream(digest)
	if err != nil || rc == nil {
		t.Fatalf("GetStream failed: %v", err)
	}
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	if !bytes.Equal(got, payload) {
		t.Fatalf("GetStream payload mismatch: %q", string(got))
	}

	if rcMiss, err := remote.GetStream(model.SHA256Prefix + strings.Repeat("0", 64)); err != nil || rcMiss != nil {
		t.Fatalf("expected (nil,nil) on 404 GetStream, got rc=%v err=%v", rcMiss, err)
	}
	if _, err := remote.GetStream(model.SHA256Prefix + strings.Repeat("1", 64)); !errors.Is(err, model.ErrCorruptedBlob) {
		t.Fatalf("expected ErrCorruptedBlob on 422 GetStream, got %v", err)
	}
	if _, err := remote.GetStream(model.SHA256Prefix + strings.Repeat("2", 64)); !errors.Is(err, model.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized on 403 GetStream, got %v", err)
	}

	gotDigest, err := remote.CheckpointDigest("org/repo", "default", "cp-1234")
	if err != nil || gotDigest == "" {
		t.Fatalf("CheckpointDigest failed: %q err=%v", gotDigest, err)
	}

	gotBind, err := remote.FindByTree("org/repo", "default", strings.Repeat("b", 40))
	if err != nil || gotBind == nil || gotBind.CheckpointID != "cp-1234" {
		t.Fatalf("FindByTree failed: %+v err=%v", gotBind, err)
	}
}
