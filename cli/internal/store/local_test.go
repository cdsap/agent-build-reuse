package store

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

func TestLocalFileStoreBlobsCheckpointsAndBindings(t *testing.T) {
	st := NewLocalFileStore(t.TempDir())

	// 1. Blob Put / Exists / Get / idempotent re-Put
	payload := []byte("deterministic-blob-content")
	ref, err := st.Put(payload)
	if err != nil {
		t.Fatalf("Put failed: %v", err)
	}
	if ref.SizeBytes != int64(len(payload)) {
		t.Fatalf("unexpected size: %d", ref.SizeBytes)
	}
	ok, err := st.Exists(ref.Digest)
	if err != nil || !ok {
		t.Fatalf("Exists = %v, %v", ok, err)
	}
	if ref2, err := st.Put(payload); err != nil || ref2.Digest != ref.Digest {
		t.Fatalf("idempotent Put failed: %+v %v", ref2, err)
	}
	got, err := st.Get(ref.Digest)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("Get mismatch: %q %v", string(got), err)
	}

	// Missing blob returns nil, nil
	missing, err := st.Get(model.SHA256Bytes([]byte("not-stored")))
	if err != nil || missing != nil {
		t.Fatalf("expected nil for missing blob, got %v, %v", missing, err)
	}

	// Corrupted blob on disk triggers ErrCorruptedBlob on Get and Put
	p, err := st.BlobPath(ref.Digest)
	if err != nil {
		t.Fatalf("BlobPath failed: %v", err)
	}
	if err := os.WriteFile(p, []byte("tampered"), 0o644); err != nil {
		t.Fatalf("corrupting blob failed: %v", err)
	}
	if _, err := st.Get(ref.Digest); !errors.Is(err, model.ErrCorruptedBlob) {
		t.Fatalf("expected ErrCorruptedBlob on Get, got %v", err)
	}
	if _, err := st.Put(payload); !errors.Is(err, model.ErrCorruptedBlob) {
		t.Fatalf("expected ErrCorruptedBlob on Put over corrupted blob, got %v", err)
	}

	// 2. Checkpoint publish, idempotency, conflict, and digest
	treeSHA := strings.Repeat("a", 40)
	commitSHA := strings.Repeat("b", 40)
	cp := model.Checkpoint{
		CheckpointID: "cp-1",
		RepositoryID: "org/repo",
		Namespace:    "default",
		SourceState:  model.SourceState{GitTreeSHA: model.StrPtr(treeSHA)},
		TrustPolicy:  model.TrustPolicy{ProducerType: "trusted-agent", ProducerIdentity: "agent-1"},
		CreatedAt:    "2026-01-01T00:00:00Z",
	}
	digest, err := st.PublishCheckpoint(cp)
	if err != nil || digest == "" {
		t.Fatalf("PublishCheckpoint failed: %s %v", digest, err)
	}
	// Identical republish is idempotent
	if digest2, err := st.PublishCheckpoint(cp); err != nil || digest2 != digest {
		t.Fatalf("idempotent PublishCheckpoint failed: %s %v", digest2, err)
	}
	// Mutated checkpoint with same ID -> ErrConflict
	cpConflict := cp
	cpConflict.TrustPolicy.ProducerIdentity = "attacker"
	if _, err := st.PublishCheckpoint(cpConflict); !errors.Is(err, model.ErrConflict) {
		t.Fatalf("expected ErrConflict on mutated checkpoint, got %v", err)
	}
	// ReadCheckpoint & CheckpointDigest
	readCp, err := st.ReadCheckpoint("org/repo", "default", "cp-1")
	if err != nil || readCp == nil || readCp.CheckpointID != "cp-1" {
		t.Fatalf("ReadCheckpoint failed: %+v %v", readCp, err)
	}
	gotDigest, err := st.CheckpointDigest("org/repo", "default", "cp-1")
	if err != nil || gotDigest != digest {
		t.Fatalf("CheckpointDigest mismatch: got=%s want=%s err=%v", gotDigest, digest, err)
	}

	// 3. Commit binding CAS & lookup by commit / tree
	binding := model.CommitBinding{
		RepositoryID:     "org/repo",
		Namespace:        "default",
		CommitSHA:        commitSHA,
		TreeSHA:          treeSHA,
		CheckpointID:     "cp-1",
		CheckpointDigest: digest,
		Revision:         1,
		PublishedAt:      "2026-01-01T00:00:01Z",
	}
	bound, err := st.BindCommit(binding, nil)
	if err != nil || bound.Revision != 1 {
		t.Fatalf("BindCommit failed: %+v %v", bound, err)
	}
	// Idempotent re-bind returns existing
	if again, err := st.BindCommit(binding, nil); err != nil || again.Revision != 1 {
		t.Fatalf("idempotent BindCommit failed: %+v %v", again, err)
	}
	// Conflicting rebind without expectedPreviousRevision -> ErrConflict
	binding2 := binding
	binding2.CheckpointID = "cp-2"
	if _, err := st.BindCommit(binding2, nil); !errors.Is(err, model.ErrConflict) {
		t.Fatalf("expected ErrConflict on unconditioned rebind, got %v", err)
	}
	// CAS rebind with matching expectedPreviousRevision -> revision 2
	prev := int64(1)
	updated, err := st.BindCommit(binding2, &prev)
	if err != nil || updated.Revision != 2 {
		t.Fatalf("CAS BindCommit failed: %+v %v", updated, err)
	}
	byCommit, err := st.FindByCommit("org/repo", "default", commitSHA)
	if err != nil || byCommit == nil || byCommit.CheckpointID != "cp-2" || byCommit.Revision != 2 {
		t.Fatalf("FindByCommit unexpected: %+v %v", byCommit, err)
	}
	byTree, err := st.FindByTree("org/repo", "default", treeSHA)
	if err != nil || byTree == nil || byTree.CheckpointID != "cp-2" {
		t.Fatalf("FindByTree unexpected: %+v %v", byTree, err)
	}
}

func TestSessionJournalAndStagingStores(t *testing.T) {
	tmp := t.TempDir()

	// FileSessionStore
	ss := NewFileSessionStore(filepath.Join(tmp, "sessions"))
	s1 := model.AgentSession{SchemaVersion: 1, RepositoryID: "repoA", SessionID: "s1", CreatedAt: "2026-01-01T00:00:01Z"}
	s2 := model.AgentSession{SchemaVersion: 1, RepositoryID: "repoA", SessionID: "s2", CreatedAt: "2026-01-01T00:00:02Z"}
	s3 := model.AgentSession{SchemaVersion: 1, RepositoryID: "repoB", SessionID: "s3", CreatedAt: "2026-01-01T00:00:03Z"}
	for _, s := range []model.AgentSession{s2, s1, s3} {
		if err := ss.SaveSession(s); err != nil {
			t.Fatalf("SaveSession failed: %v", err)
		}
	}
	loaded, err := ss.LoadSession("s1")
	if err != nil || loaded == nil || loaded.SessionID != "s1" {
		t.Fatalf("LoadSession failed: %+v %v", loaded, err)
	}
	latestA, err := ss.LatestSession("repoA")
	if err != nil || latestA == nil || latestA.SessionID != "s2" {
		t.Fatalf("LatestSession(repoA) = %+v %v", latestA, err)
	}

	// FileInvocationJournalStore
	js := NewFileInvocationJournalStore(filepath.Join(tmp, "journal"))
	seq, err := js.NextSequence("s1")
	if err != nil || seq != 1 {
		t.Fatalf("NextSequence initial = %d %v", seq, err)
	}
	if err := js.WriteActiveInvocation(model.ActiveInvocationPointer{SchemaVersion: 1, SessionID: "s1", InvocationID: "inv-1"}); err != nil {
		t.Fatalf("WriteActiveInvocation failed: %v", err)
	}
	if err := js.ClearActiveInvocation("s1"); err != nil {
		t.Fatalf("ClearActiveInvocation failed: %v", err)
	}
	rec := model.InvocationRecord{
		Invocation: model.BuildInvocation{
			SessionID:    "s1",
			InvocationID: "inv-1",
			Sequence:     1,
			Outcome:      "SUCCEEDED",
		},
		Completed:             true,
		EligibleForCheckpoint: true,
	}
	if err := js.SaveInvocation(rec); err != nil {
		t.Fatalf("SaveInvocation failed: %v", err)
	}
	if next, err := js.NextSequence("s1"); err != nil || next != 2 {
		t.Fatalf("NextSequence after save = %d %v", next, err)
	}
	invs, err := js.ListInvocations("s1")
	if err != nil || len(invs) != 1 || invs[0].Invocation.InvocationID != "inv-1" {
		t.Fatalf("ListInvocations unexpected: %+v %v", invs, err)
	}

	obs := model.TaskKeyObservation{
		InvocationSequence: 1,
		TaskPath:           ":compileJava",
		NativeKey:          "0123456789abcdef0123456789abcdef",
		Origin:             "LOCAL_AGENT",
		SourceTreeSHA:      strings.Repeat("a", 40),
		Provenance:         "BUILD_OP_LISTENER",
	}
	if err := js.AppendKeyObservation("s1", obs); err != nil {
		t.Fatalf("AppendKeyObservation failed: %v", err)
	}
	allObs, err := js.ReadKeyObservations("s1")
	if err != nil || len(allObs) != 1 || allObs[0].TaskPath != ":compileJava" {
		t.Fatalf("ReadKeyObservations unexpected: %+v %v", allObs, err)
	}

	// StagingCacheStore
	staging := NewStagingCacheStore(filepath.Join(tmp, "staging"))
	key := "0123456789abcdef0123456789abcdef"
	meta, err := staging.StageBytes(key, []byte("cached-task-archive"), "LOCAL_AGENT", "inv-1")
	if err != nil || meta.NativeKey != key {
		t.Fatalf("StageBytes failed: %+v %v", meta, err)
	}
	list, err := staging.ListEntries()
	if err != nil || len(list) != 1 {
		t.Fatalf("ListEntries = %+v %v", list, err)
	}
	gotMeta, gotBytes, err := staging.ReadVerified(key)
	if err != nil || gotMeta == nil || string(gotBytes) != "cached-task-archive" {
		t.Fatalf("ReadVerified failed: %+v %q %v", gotMeta, string(gotBytes), err)
	}
	// Tampering with staged payload must be rejected with ErrCorruptedBlob
	if err := os.WriteFile(filepath.Join(tmp, "staging", "entries", key), []byte("corrupted"), 0o644); err != nil {
		t.Fatalf("tampering failed: %v", err)
	}
	if _, _, err := staging.ReadVerified(key); !errors.Is(err, model.ErrCorruptedBlob) {
		t.Fatalf("expected ErrCorruptedBlob on tampered staged entry, got %v", err)
	}
	// Invalid cache key rejected
	if _, err := staging.StageBytes("../escape", []byte("x"), "LOCAL_AGENT", "inv-1"); err == nil {
		t.Fatalf("expected invalid cache key error")
	}
}
