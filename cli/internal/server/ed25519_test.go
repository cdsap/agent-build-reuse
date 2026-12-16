package server

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

func TestZeroTrustEd25519ServerAndServerlessRoundTrip(t *testing.T) {
	priv, pub, err := model.GenerateEd25519Keypair()
	if err != nil {
		t.Fatal(err)
	}
	_, wrongPub, err := model.GenerateEd25519Keypair()
	if err != nil {
		t.Fatal(err)
	}

	repoID := "cdsap/ed25519-demo"
	tokens := []ScopedToken{
		{Token: "prod-tok", Subject: "agent", RepositoryID: repoID, Namespace: "default", Roles: []string{RoleProducerWrite, RolePromoterBind, RoleCIRead}},
		{Token: "ci-tok", Subject: "ci", RepositoryID: repoID, Namespace: "default", Roles: []string{RoleCIRead}},
	}

	// Server ONLY holds the Ed25519 PUBLIC key (zero-trust: cannot forge checkpoints).
	objStore := store.NewLocalObjectStore(t.TempDir())
	srv := NewScopedServer(objStore, tokens, pub)
	srv.Logger = nil
	httpSrv := httptest.NewServer(srv.Handler())
	defer httpSrv.Close()

	treeSHA := strings.Repeat("b", 40)
	cp := model.Checkpoint{
		SchemaVersion:         model.SchemaVersionV1,
		CheckpointID:          "cp-ed25519-1",
		RepositoryID:          repoID,
		Namespace:             "default",
		SourceState:           model.SourceState{SchemaVersion: 1, GitTreeSHA: model.StrPtr(treeSHA), ExternalInputsDigest: model.SHA256String(""), ExternalInputKeys: []string{}, UntrackedPolicy: "EXCLUDE"},
		SelectedInvocationIDs: []string{"inv-1"},
		RequestedTaskCoverage: []string{":app:assemble"},
		CacheEntries:          []model.CacheEntry{},
		StateArtifacts:        []model.StateArtifact{},
		TrustPolicy:           model.TrustPolicy{ProducerType: "trusted-agent", ProducerIdentity: "agent"},
		CreatedAt:             time.Now().UTC().Format(time.RFC3339Nano),
	}

	// 1. Unsigned producer client MUST be rejected by public-key server (403 Forbidden).
	unsignedProd, _ := store.NewHttpRemoteCheckpointStore(httpSrv.URL, repoID, "default", "prod-tok", "")
	if _, err := unsignedProd.PublishCheckpoint(cp); err == nil {
		t.Fatalf("expected unsigned producer publish to fail against Ed25519 public-key server")
	}

	// 2. Signed producer with Ed25519 private key succeeds.
	signedProd, _ := store.NewHttpRemoteCheckpointStore(httpSrv.URL, repoID, "default", "prod-tok", priv)
	if _, err := signedProd.PublishCheckpoint(cp); err != nil {
		t.Fatalf("signed Ed25519 publish failed: %v", err)
	}

	// 3. Zero-secret CI consumer with ONLY Ed25519 public key verifies and reads checkpoint.
	ciClient, _ := store.NewHttpRemoteCheckpointStore(httpSrv.URL, repoID, "default", "ci-tok", pub)
	got, err := ciClient.ReadCheckpoint(repoID, "default", cp.CheckpointID)
	if err != nil || got == nil || got.CheckpointID != cp.CheckpointID {
		t.Fatalf("CI Ed25519 read failed: cp=%v err=%v", got, err)
	}

	// 4. CI consumer with wrong Ed25519 public key rejects checkpoint.
	badCI, _ := store.NewHttpRemoteCheckpointStore(httpSrv.URL, repoID, "default", "ci-tok", wrongPub)
	if _, err := badCI.ReadCheckpoint(repoID, "default", cp.CheckpointID); err == nil {
		t.Fatalf("expected CI consumer with wrong Ed25519 public key to reject checkpoint")
	}

	// 5. Serverless direct ObjectStoreCheckpointStore round-trip with Ed25519 private -> public key.
	directObjects := store.NewLocalObjectStore(t.TempDir())
	directProd, err := store.NewObjectStoreCheckpointStore(directObjects, repoID, "default", priv)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := directProd.PublishCheckpoint(cp); err != nil {
		t.Fatalf("serverless direct Ed25519 publish failed: %v", err)
	}
	directCI, err := store.NewObjectStoreCheckpointStore(directObjects, repoID, "default", pub)
	if err != nil {
		t.Fatal(err)
	}
	gotDirect, err := directCI.ReadCheckpoint(repoID, "default", cp.CheckpointID)
	if err != nil || gotDirect == nil || gotDirect.CheckpointID != cp.CheckpointID {
		t.Fatalf("serverless direct Ed25519 read failed: cp=%v err=%v", gotDirect, err)
	}
	// Direct store cannot publish with public key only.
	cp2 := cp
	cp2.CheckpointID = "cp-ed25519-2"
	if _, err := directCI.PublishCheckpoint(cp2); err == nil {
		t.Fatalf("expected serverless publish with public key only to fail")
	}
}
