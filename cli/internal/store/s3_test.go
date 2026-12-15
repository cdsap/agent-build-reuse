package store

import (
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

func TestS3ObjectStoreCRUDAndSigV4(t *testing.T) {
	var (
		mu      sync.Mutex
		objects = map[string][]byte{}
		auths   []string
		fail503 = true
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if auth := r.Header.Get("Authorization"); auth != "" {
			auths = append(auths, auth)
		}
		key := strings.TrimPrefix(r.URL.Path, "/my-bucket/")
		switch r.Method {
		case http.MethodGet:
			if fail503 && strings.Contains(key, "retry-key") {
				fail503 = false
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte("busy"))
				return
			}
			data, ok := objects[key]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			sum := md5.Sum(data)
			w.Header().Set("ETag", `"`+hex.EncodeToString(sum[:])+`"`)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data)
		case http.MethodHead:
			data, ok := objects[key]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			sum := md5.Sum(data)
			w.Header().Set("ETag", `"`+hex.EncodeToString(sum[:])+`"`)
			w.WriteHeader(http.StatusOK)
		case http.MethodPut:
			body, _ := io.ReadAll(r.Body)
			if r.Header.Get("If-None-Match") == "*" {
				if _, exists := objects[key]; exists {
					w.WriteHeader(http.StatusPreconditionFailed)
					return
				}
			}
			objects[key] = body
			sum := md5.Sum(body)
			w.Header().Set("ETag", `"`+hex.EncodeToString(sum[:])+`"`)
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()

	s3 := &S3ObjectStore{
		Bucket:         "my-bucket",
		Prefix:         "abr-prefix",
		Region:         "us-west-2",
		Endpoint:       srv.URL,
		ForcePathStyle: true,
		Credentials: S3Credentials{
			AccessKeyID:     "AKIAIOSFODNN7EXAMPLE",
			SecretAccessKey: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
			SessionToken:    "tok-123",
		},
		Client:  srv.Client(),
		NowFunc: func() time.Time { return time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC) },
	}

	// PutObject + ExistsObject + GetObject
	if err := s3.PutObject("a/b.txt", []byte("hello-s3"), "text/plain"); err != nil {
		t.Fatalf("PutObject: %v", err)
	}
	exists, err := s3.ExistsObject("a/b.txt")
	if err != nil || !exists {
		t.Fatalf("ExistsObject: exists=%v err=%v", exists, err)
	}
	got, err := s3.GetObject("a/b.txt")
	if err != nil || string(got) != "hello-s3" {
		t.Fatalf("GetObject: got=%q err=%v", got, err)
	}

	// Missing object returns nil, nil
	missing, err := s3.GetObject("does-not-exist")
	if err != nil || missing != nil {
		t.Fatalf("missing GetObject: data=%v err=%v", missing, err)
	}

	// PutObjectIfAbsent: first succeeds, identical retry succeeds (ETag match), different payload fails with ErrConflict
	if err := s3.PutObjectIfAbsent("imm/k1", []byte("immutable-data"), "application/octet-stream"); err != nil {
		t.Fatalf("PutObjectIfAbsent 1: %v", err)
	}
	if err := s3.PutObjectIfAbsent("imm/k1", []byte("immutable-data"), "application/octet-stream"); err != nil {
		t.Fatalf("PutObjectIfAbsent idempotent: %v", err)
	}
	if err := s3.PutObjectIfAbsent("imm/k1", []byte("tampered"), "application/octet-stream"); !errors.Is(err, model.ErrConflict) {
		t.Fatalf("expected ErrConflict on tampered PutObjectIfAbsent, got %v", err)
	}

	// Streaming PUT + GET + transient 503 retry on GET
	if err := s3.PutObjectIfAbsentStream("retry-key", bytes.NewReader([]byte("stream-body")), 11, "application/octet-stream"); err != nil {
		t.Fatalf("PutObjectIfAbsentStream: %v", err)
	}
	rc, _, err := s3.GetObjectStream("retry-key")
	if err != nil || rc == nil {
		t.Fatalf("GetObjectStream: rc=%v err=%v", rc, err)
	}
	streamed, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(streamed) != "stream-body" {
		t.Fatalf("streamed mismatch: %q", streamed)
	}

	// Verify SigV4 headers were emitted
	mu.Lock()
	defer mu.Unlock()
	if len(auths) == 0 {
		t.Fatalf("expected SigV4 Authorization headers")
	}
	for _, a := range auths {
		if !strings.HasPrefix(a, "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20261215/us-west-2/s3/aws4_request, SignedHeaders=") {
			t.Fatalf("unexpected SigV4 Authorization header: %s", a)
		}
	}
}

func TestS3ObjectURLStyles(t *testing.T) {
	vh := &S3ObjectStore{Bucket: "my-bucket", Region: "eu-west-1", Prefix: "p1"}
	u, err := vh.objectURL("blobs/sha256/ab/abcd")
	if err != nil {
		t.Fatalf("objectURL virtual-hosted: %v", err)
	}
	if u != "https://my-bucket.s3.eu-west-1.amazonaws.com/p1/blobs/sha256/ab/abcd" {
		t.Fatalf("unexpected virtual-hosted URL: %s", u)
	}

	ps := &S3ObjectStore{Bucket: "my-bucket", Region: "us-east-1", Endpoint: "https://acct.r2.cloudflarestorage.com", ForcePathStyle: true}
	u2, err := ps.objectURL("blobs/sha256/ab/abcd")
	if err != nil {
		t.Fatalf("objectURL path-style: %v", err)
	}
	if u2 != "https://acct.r2.cloudflarestorage.com/my-bucket/blobs/sha256/ab/abcd" {
		t.Fatalf("unexpected path-style URL: %s", u2)
	}
}
