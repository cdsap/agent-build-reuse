package store

import (
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

func TestDoWithRetryContextCancelsImmediatelyDuringBackoff(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		attempts.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, _, err := doWithRetryContext(ctx, srv.Client(), 5, 5*time.Second, 1024, func(c context.Context) (*http.Request, error) {
		return http.NewRequestWithContext(c, http.MethodGet, srv.URL, nil)
	})
	elapsed := time.Since(start)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded, got %v", err)
	}
	if elapsed > 500*time.Millisecond {
		t.Fatalf("expected fast cancellation during backoff, took %v", elapsed)
	}
	if attempts.Load() != 1 {
		t.Fatalf("expected 1 attempt before backoff cancel, got %d", attempts.Load())
	}
}

func TestReadBoundedRejectsOversizedBody(t *testing.T) {
	got, err := readBounded(strings.NewReader("hello"), 5)
	if err != nil || string(got) != "hello" {
		t.Fatalf("expected exact-limit read to succeed, got %q err=%v", string(got), err)
	}
	if _, err := readBounded(strings.NewReader("hello!"), 5); err == nil {
		t.Fatal("expected oversized response body error")
	}
}

func TestGCSPutObjectIfAbsent412UsesLightweightMD5Metadata(t *testing.T) {
	payload := []byte("large-android-apk-shard")
	sum := md5.Sum(payload)
	md5B64 := base64.StdEncoding.EncodeToString(sum[:])

	var mediaGets atomic.Int32
	var metaGets atomic.Int32

	mockGCS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/upload/storage/v1/"):
			w.WriteHeader(http.StatusPreconditionFailed)
		case r.Method == http.MethodGet && r.URL.Query().Get("fields") == "md5Hash":
			metaGets.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]string{"md5Hash": md5B64})
		case r.Method == http.MethodGet && r.URL.Query().Get("alt") == "media":
			mediaGets.Add(1)
			_, _ = w.Write(payload)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockGCS.Close()

	gcs := NewGCSObjectStore("test-bucket", "abr-v1")
	gcs.BaseURL = mockGCS.URL
	gcs.Client = mockGCS.Client()
	gcs.TokenProvider = nil

	// Matching md5Hash resolves 412 conflict without downloading the full media object.
	if err := gcs.PutObjectIfAbsent("blobs/sha256/ab/abcd", payload, "application/octet-stream"); err != nil {
		t.Fatalf("expected idempotent 412 success via md5Hash metadata, got %v", err)
	}
	if metaGets.Load() != 1 || mediaGets.Load() != 0 {
		t.Fatalf("expected 1 metadata GET and 0 full media GETs, got meta=%d media=%d", metaGets.Load(), mediaGets.Load())
	}

	// Mismatched payload returns ErrConflict without downloading full object.
	if err := gcs.PutObjectIfAbsent("blobs/sha256/ab/abcd", []byte("different"), "application/octet-stream"); !errors.Is(err, model.ErrConflict) {
		t.Fatalf("expected model.ErrConflict on md5 mismatch, got %v", err)
	}
	if mediaGets.Load() != 0 {
		t.Fatalf("expected 0 full media GETs on mismatch, got %d", mediaGets.Load())
	}
}

func TestRemoteErrorPreservesSentinelAndUnderlyingErrorChain(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("{not-json"))
	}))
	defer srv.Close()

	remote, err := NewHttpRemoteCheckpointStore(srv.URL, "org/repo", "default", "tok", "")
	if err != nil {
		t.Fatal(err)
	}
	remote.RetryAttempts = 1
	_, _, err = remote.negotiateDirectUpload(strings.Repeat("a", 64))
	if !errors.Is(err, model.ErrStorage) {
		t.Fatalf("expected model.ErrStorage sentinel, got %v", err)
	}
	var synErr *json.SyntaxError
	if !errors.As(err, &synErr) {
		t.Fatalf("expected wrapped *json.SyntaxError via multi-%%w, got %T: %v", err, err)
	}
}
