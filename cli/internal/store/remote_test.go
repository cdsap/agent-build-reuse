package store

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

func TestHttpRemoteCheckpointStoreErrorMappingAndSignatures(t *testing.T) {
	secret := "remote-test-hmac"
	repoID := "org/app"
	ns := "default"
	validBlob := []byte("remote-blob-bytes")
	validDigest := model.SHA256Bytes(validBlob)
	missingDigest := model.SHA256Bytes([]byte("missing"))
	corruptDigest := model.SHA256Bytes([]byte("corrupt-on-wire"))
	remoteCorruptDigest := model.SHA256Bytes([]byte("remote-422"))

	cp := model.Checkpoint{
		SchemaVersion:         1,
		CheckpointID:          "cp-signed",
		RepositoryID:          repoID,
		Namespace:             ns,
		SourceState:           model.SourceState{GitTreeSHA: model.StrPtr(strings.Repeat("1", 40)), ExternalInputKeys: []string{}},
		SelectedInvocationIDs: []string{"inv-1"},
		RequestedTaskCoverage: []string{},
		CacheEntries:          []model.CacheEntry{},
		StateArtifacts:        []model.StateArtifact{},
		TrustPolicy:           model.TrustPolicy{ProducerType: "trusted-agent", ProducerIdentity: "agent"},
		CreatedAt:             "2026-01-01T00:00:00Z",
	}
	cpBytes, err := model.CanonicalMarshal(cp)
	if err != nil {
		t.Fatalf("marshal cp: %v", err)
	}
	goodSig := model.SignManifest(secret, repoID, ns, cpBytes)

	var seenIfNoneMatch, seenIfMatch string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer good-tok" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("unauthorized"))
			return
		}
		p := r.URL.Path
		switch {
		case strings.HasSuffix(p, "/cas/missing") && r.Method == http.MethodPost:
			resp, _ := model.CanonicalMarshal(model.BatchMissingResponse{
				SchemaVersion:  1,
				MissingDigests: []string{missingDigest},
			})
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(resp)

		case strings.Contains(p, "/blobs/sha256/"):
			hexPart := p[strings.LastIndex(p, "/")+1:]
			d := model.SHA256Prefix + hexPart
			switch r.Method {
			case http.MethodPut:
				if d == corruptDigest {
					w.WriteHeader(http.StatusConflict)
					return
				}
				w.WriteHeader(http.StatusCreated)
			case http.MethodHead:
				if d == validDigest {
					w.WriteHeader(http.StatusOK)
				} else {
					w.WriteHeader(http.StatusNotFound)
				}
			case http.MethodGet:
				switch d {
				case validDigest:
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write(validBlob)
				case corruptDigest:
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte("wrong-bytes"))
				case remoteCorruptDigest:
					w.WriteHeader(http.StatusUnprocessableEntity)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}

		case strings.HasSuffix(p, "/checkpoints/cp-signed") && r.Method == http.MethodPut:
			if r.Header.Get(model.SignatureHeader) != goodSig {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusCreated)

		case strings.HasSuffix(p, "/checkpoints/cp-signed") && r.Method == http.MethodGet:
			w.Header().Set(model.SignatureHeader, goodSig)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(cpBytes)

		case strings.HasSuffix(p, "/checkpoints/cp-bad-sig") && r.Method == http.MethodGet:
			w.Header().Set(model.SignatureHeader, "hmac-sha256:bad")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(cpBytes)

		case strings.HasSuffix(p, "/checkpoints/cp-missing-blobs") && r.Method == http.MethodPut:
			w.WriteHeader(http.StatusPreconditionFailed)

		case strings.Contains(p, "/bindings/commits/") && r.Method == http.MethodPut:
			seenIfNoneMatch = r.Header.Get("If-None-Match")
			seenIfMatch = r.Header.Get("If-Match")
			if seenIfMatch == "99" {
				w.WriteHeader(http.StatusConflict)
				return
			}
			w.WriteHeader(http.StatusCreated)

		case strings.Contains(p, "/bindings/commits/") && r.Method == http.MethodGet:
			b, _ := model.CanonicalMarshal(model.CommitBinding{
				SchemaVersion: 1,
				RepositoryID:  repoID,
				Namespace:     ns,
				CommitSHA:     strings.Repeat("2", 40),
				TreeSHA:       strings.Repeat("1", 40),
				CheckpointID:  "cp-signed",
				Revision:      1,
			})
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(b)

		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	remote, err := NewHttpRemoteCheckpointStore(srv.URL, repoID, ns, "good-tok", secret)
	if err != nil {
		t.Fatalf("NewHttpRemoteCheckpointStore: %v", err)
	}
	remote.Client = srv.Client()

	// Blob Put/Exists/Get + corruption & conflict mapping
	if ref, err := remote.Put(validBlob); err != nil || ref.Digest != validDigest {
		t.Fatalf("Put valid: %+v %v", ref, err)
	}
	if _, err := remote.Put([]byte("corrupt-on-wire")); !errors.Is(err, model.ErrConflict) {
		t.Fatalf("expected ErrConflict on 409 PUT, got %v", err)
	}
	if ok, err := remote.Exists(validDigest); err != nil || !ok {
		t.Fatalf("Exists valid = %v %v", ok, err)
	}
	if got, err := remote.Get(validDigest); err != nil || !bytes.Equal(got, validBlob) {
		t.Fatalf("Get valid = %q %v", string(got), err)
	}
	if _, err := remote.Get(corruptDigest); !errors.Is(err, model.ErrCorruptedBlob) {
		t.Fatalf("expected ErrCorruptedBlob on hash mismatch, got %v", err)
	}
	if _, err := remote.Get(remoteCorruptDigest); !errors.Is(err, model.ErrCorruptedBlob) {
		t.Fatalf("expected ErrCorruptedBlob on 422, got %v", err)
	}

	// FindMissing batch deduplication
	miss, err := remote.FindMissing([]string{validDigest, missingDigest, missingDigest})
	if err != nil || !miss[missingDigest] || miss[validDigest] {
		t.Fatalf("FindMissing unexpected: %v %v", miss, err)
	}

	// Publish & verified Read + untrusted bad signature
	if _, err := remote.PublishCheckpoint(cp); err != nil {
		t.Fatalf("PublishCheckpoint: %v", err)
	}
	cpMissingBlobs := cp
	cpMissingBlobs.CheckpointID = "cp-missing-blobs"
	if _, err := remote.PublishCheckpoint(cpMissingBlobs); !errors.Is(err, model.ErrIncomplete) {
		t.Fatalf("expected ErrIncomplete on 412, got %v", err)
	}
	readCp, err := remote.ReadCheckpoint(repoID, ns, "cp-signed")
	if err != nil || readCp == nil || readCp.CheckpointID != "cp-signed" {
		t.Fatalf("ReadCheckpoint signed: %+v %v", readCp, err)
	}
	if _, err := remote.ReadCheckpoint(repoID, ns, "cp-bad-sig"); !errors.Is(err, model.ErrUntrusted) {
		t.Fatalf("expected ErrUntrusted on bad signature, got %v", err)
	}

	// BindCommit headers (If-None-Match vs If-Match) & FindByCommit
	binding := model.CommitBinding{
		RepositoryID: repoID,
		Namespace:    ns,
		CommitSHA:    strings.Repeat("2", 40),
		TreeSHA:      strings.Repeat("1", 40),
		CheckpointID: "cp-signed",
		Revision:     1,
	}
	if _, err := remote.BindCommit(binding, nil); err != nil || seenIfNoneMatch != "*" {
		t.Fatalf("BindCommit initial failed: err=%v If-None-Match=%q", err, seenIfNoneMatch)
	}
	badRev := int64(99)
	if _, err := remote.BindCommit(binding, &badRev); !errors.Is(err, model.ErrConflict) || seenIfMatch != "99" {
		t.Fatalf("expected ErrConflict on If-Match=99, got err=%v If-Match=%q", err, seenIfMatch)
	}
	if found, err := remote.FindByCommit(repoID, ns, binding.CommitSHA); err != nil || found == nil || found.CheckpointID != "cp-signed" {
		t.Fatalf("FindByCommit unexpected: %+v %v", found, err)
	}

	// Unauthorized mapping
	remote.BearerToken = "bad-tok"
	if _, err := remote.Get(validDigest); !errors.Is(err, model.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized on 401, got %v", err)
	}
}
