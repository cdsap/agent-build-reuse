package store

import (
	"bytes"
	"errors"
	"io"
	"testing"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

func TestObjectStoreCheckpointStoreFullLifecycle(t *testing.T) {
	objStore := NewLocalObjectStore(t.TempDir())
	cs, err := NewObjectStoreCheckpointStore(objStore, "cdsap/agent-build-reuse", "default", "top-secret-hmac")
	if err != nil {
		t.Fatalf("NewObjectStoreCheckpointStore: %v", err)
	}

	// 1. Put + PutStream + Get + GetStream + FindMissing
	b1 := []byte("artifact-payload-one")
	ref1, err := cs.Put(b1)
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	b2 := []byte("artifact-payload-two-streamed")
	d2 := model.SHA256Bytes(b2)
	ref2, err := cs.PutStream(bytes.NewReader(b2), d2, int64(len(b2)))
	if err != nil || ref2.Digest != d2 {
		t.Fatalf("PutStream: ref=%+v err=%v", ref2, err)
	}

	got1, err := cs.Get(ref1.Digest)
	if err != nil || !bytes.Equal(got1, b1) {
		t.Fatalf("Get: got=%q err=%v", got1, err)
	}
	rc, err := cs.GetStream(d2)
	if err != nil || rc == nil {
		t.Fatalf("GetStream: rc=%v err=%v", rc, err)
	}
	got2, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil || !bytes.Equal(got2, b2) {
		t.Fatalf("GetStream read: got=%q err=%v", got2, err)
	}

	missingDigest := model.SHA256Bytes([]byte("not-uploaded"))
	missing, err := cs.FindMissing([]string{ref1.Digest, d2, missingDigest, missingDigest})
	if err != nil {
		t.Fatalf("FindMissing: %v", err)
	}
	if len(missing) != 1 || !missing[missingDigest] {
		t.Fatalf("unexpected FindMissing result: %+v", missing)
	}

	// 2. Complete-before-publish guard rejects missing blob
	badCP := model.Checkpoint{
		SchemaVersion: model.SchemaVersionV1,
		CheckpointID:  "cp-missing-blob",
		RepositoryID:  "cdsap/agent-build-reuse",
		Namespace:     "default",
		CreatedAt:     "2026-12-15T12:00:00Z",
		StateArtifacts: []model.StateArtifact{
			{LogicalPath: "app/build", Kind: "BUILD_OUTPUT", Profile: "OUTPUTS_ONLY", BlobDigest: missingDigest, SizeBytes: 12},
		},
	}
	if _, err := cs.PublishCheckpoint(badCP); !errors.Is(err, model.ErrConflict) {
		t.Fatalf("expected ErrConflict for missing blob, got %v", err)
	}

	// 3. Publish signed checkpoint + ReadCheckpoint verifies HMAC
	goodCP := badCP
	goodCP.CheckpointID = "cp-signed-1"
	goodCP.StateArtifacts = []model.StateArtifact{
		{LogicalPath: "app/build", Kind: "BUILD_OUTPUT", Profile: "OUTPUTS_ONLY", BlobDigest: ref1.Digest, SizeBytes: ref1.SizeBytes},
	}
	cpDigest, err := cs.PublishCheckpoint(goodCP)
	if err != nil || cpDigest == "" {
		t.Fatalf("PublishCheckpoint: digest=%q err=%v", cpDigest, err)
	}
	readCP, err := cs.ReadCheckpoint("cdsap/agent-build-reuse", "default", "cp-signed-1")
	if err != nil || readCP == nil || readCP.CheckpointID != "cp-signed-1" {
		t.Fatalf("ReadCheckpoint: cp=%+v err=%v", readCP, err)
	}
	gotDigest, err := cs.CheckpointDigest("cdsap/agent-build-reuse", "default", "cp-signed-1")
	if err != nil || gotDigest != cpDigest {
		t.Fatalf("CheckpointDigest mismatch: %s vs %s (err=%v)", gotDigest, cpDigest, err)
	}

	// Wrong signing secret rejects checkpoint
	wrongSecretCS, _ := NewObjectStoreCheckpointStore(objStore, "cdsap/agent-build-reuse", "default", "wrong-secret")
	if _, err := wrongSecretCS.ReadCheckpoint("cdsap/agent-build-reuse", "default", "cp-signed-1"); !errors.Is(err, model.ErrCorruptedBlob) {
		t.Fatalf("expected ErrCorruptedBlob with wrong HMAC secret, got %v", err)
	}

	// 4. BindCommit + FindByCommit + FindByTree + revision CAS
	commitSHA := "1111111111111111111111111111111111111111"
	treeSHA := "2222222222222222222222222222222222222222"
	binding := model.CommitBinding{
		SchemaVersion:    model.SchemaVersionV1,
		RepositoryID:     "cdsap/agent-build-reuse",
		Namespace:        "default",
		CommitSHA:        commitSHA,
		TreeSHA:          treeSHA,
		CheckpointID:     "cp-signed-1",
		CheckpointDigest: cpDigest,
		PublishedAt:      "2026-12-15T12:00:01Z",
	}
	bOut, err := cs.BindCommit(binding, nil)
	if err != nil || bOut.Revision != 1 {
		t.Fatalf("BindCommit 1: out=%+v err=%v", bOut, err)
	}
	byCommit, err := cs.FindByCommit("cdsap/agent-build-reuse", "default", commitSHA)
	if err != nil || byCommit == nil || byCommit.CheckpointID != "cp-signed-1" {
		t.Fatalf("FindByCommit: %+v err=%v", byCommit, err)
	}
	byTree, err := cs.FindByTree("cdsap/agent-build-reuse", "default", treeSHA)
	if err != nil || byTree == nil || byTree.CheckpointID != "cp-signed-1" {
		t.Fatalf("FindByTree: %+v err=%v", byTree, err)
	}

	// Conflicting rebind without expectedPreviousRevision fails
	rebind := binding
	rebind.CheckpointID = "cp-signed-2"
	if _, err := cs.BindCommit(rebind, nil); !errors.Is(err, model.ErrConflict) {
		t.Fatalf("expected ErrConflict on conflicting rebind, got %v", err)
	}
	rev1 := int64(1)
	bOut2, err := cs.BindCommit(rebind, &rev1)
	if err != nil || bOut2.Revision != 2 {
		t.Fatalf("BindCommit rev2: out=%+v err=%v", bOut2, err)
	}
}

func TestOpenRemoteStoreSchemes(t *testing.T) {
	gsStore, err := OpenRemoteStore("gs://my-gcs-bucket/team-a/cache", "org/repo", "default", "tok", "sec")
	if err != nil {
		t.Fatalf("OpenRemoteStore gs://: %v", err)
	}
	oc, ok := gsStore.(*ObjectStoreCheckpointStore)
	if !ok {
		t.Fatalf("expected *ObjectStoreCheckpointStore for gs://, got %T", gsStore)
	}
	gcs, ok := oc.Objects.(*GCSObjectStore)
	if !ok || gcs.Bucket != "my-gcs-bucket" || gcs.Prefix != "team-a/cache" {
		t.Fatalf("unexpected GCS config: %+v", oc.Objects)
	}

	s3Store, err := OpenRemoteStore("s3://my-s3-bucket/ci-prefix", "org/repo", "default", "", "sec")
	if err != nil {
		t.Fatalf("OpenRemoteStore s3://: %v", err)
	}
	ocS3, ok := s3Store.(*ObjectStoreCheckpointStore)
	if !ok {
		t.Fatalf("expected *ObjectStoreCheckpointStore for s3://, got %T", s3Store)
	}
	s3Obj, ok := ocS3.Objects.(*S3ObjectStore)
	if !ok || s3Obj.Bucket != "my-s3-bucket" || s3Obj.Prefix != "ci-prefix" {
		t.Fatalf("unexpected S3 config: %+v", ocS3.Objects)
	}

	httpStore, err := OpenRemoteStore("https://abr.example.com", "org/repo", "default", "tok", "sec")
	if err != nil {
		t.Fatalf("OpenRemoteStore https://: %v", err)
	}
	if _, ok := httpStore.(*HttpRemoteCheckpointStore); !ok {
		t.Fatalf("expected *HttpRemoteCheckpointStore for https://, got %T", httpStore)
	}

	if _, err := OpenRemoteStore("gs://", "org/repo", "default", "", ""); !errors.Is(err, model.ErrInvalidID) {
		t.Fatalf("expected ErrInvalidID for empty gs:// bucket, got %v", err)
	}
}
