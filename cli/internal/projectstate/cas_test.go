package projectstate

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/server"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

func TestContentAddressedAdapterBatchedCasDeduplicationAndRestore(t *testing.T) {
	tmp := t.TempDir()
	repoID := "org/cas-demo"

	srv := server.NewScopedServer(
		store.NewLocalObjectStore(filepath.Join(tmp, "backing")),
		[]server.ScopedToken{
			{Token: "prod-tok", Subject: "agent", RepositoryID: repoID, Namespace: "default", Roles: []string{server.RoleProducerWrite, server.RoleCIRead}},
		},
		"cas-secret",
	)
	srv.Logger = nil

	var casMissingCalls atomic.Int32
	var blobPutCalls atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/cas/missing") {
			casMissingCalls.Add(1)
		}
		if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/blobs/sha256/") {
			blobPutCalls.Add(1)
		}
		srv.Handler().ServeHTTP(w, r)
	})
	httpSrv := httptest.NewServer(handler)
	defer httpSrv.Close()

	remote, err := store.NewHttpRemoteCheckpointStore(httpSrv.URL, repoID, "default", "prod-tok", "cas-secret")
	if err != nil {
		t.Fatalf("NewHttpRemoteCheckpointStore: %v", err)
	}
	remote.Client = httpSrv.Client()

	ws := filepath.Join(tmp, "producer-ws")
	libsDir := filepath.Join(ws, "app/build/libs")
	_ = os.MkdirAll(libsDir, 0o755)
	for i := 0; i < 5; i++ {
		_ = os.WriteFile(filepath.Join(libsDir, fmt.Sprintf("lib-%d.jar", i)), []byte(fmt.Sprintf("payload-%d", i)), 0o644)
	}

	compat := model.CompatibilityRequirements{
		GradleVersion:    "9.7.1",
		JavaMajorVersion: "21",
		JavaVendor:       "Temurin",
		OSFamily:         "linux",
		OSArch:           "amd64",
		PluginVersions:   map[string]string{},
	}

	adapter := NewContentAddressedAdapter(remote)

	// 1. First capture: 1 batched /cas/missing call, 5 unique file blobs + 1 manifest blob = 6 PUTs
	rep1, err := adapter.Capture(CaptureRequest{
		WorkspaceDir:        ws,
		Profile:             ProfileOutputsOnly,
		Compatibility:       compat,
		AllowedLogicalPaths: []string{"app/build/libs"},
	})
	if err != nil {
		t.Fatalf("Capture 1 failed: %v", err)
	}
	if len(rep1.Artifacts) != 1 || rep1.Artifacts[0].Kind != KindCASFileManifest {
		t.Fatalf("unexpected artifacts: %+v", rep1.Artifacts)
	}
	if rep1.UploadedBlobs != 5 || rep1.DeduplicatedBlobs != 0 {
		t.Fatalf("Capture 1 expected 5 uploaded / 0 deduplicated, got %d / %d", rep1.UploadedBlobs, rep1.DeduplicatedBlobs)
	}
	if casMissingCalls.Load() != 1 || blobPutCalls.Load() != 6 {
		t.Fatalf("Capture 1 expected 1 /cas/missing and 6 PUTs, got %d and %d", casMissingCalls.Load(), blobPutCalls.Load())
	}

	// 2. Modify 1 of 5 files -> second capture sends 1 /cas/missing call and uploads ONLY 1 file blob + 1 manifest = 2 PUTs!
	_ = os.WriteFile(filepath.Join(libsDir, "lib-2.jar"), []byte("payload-2-updated"), 0o644)
	rep2, err := adapter.Capture(CaptureRequest{
		WorkspaceDir:        ws,
		Profile:             ProfileOutputsOnly,
		Compatibility:       compat,
		AllowedLogicalPaths: []string{"app/build/libs"},
	})
	if err != nil {
		t.Fatalf("Capture 2 failed: %v", err)
	}
	if rep2.UploadedBlobs != 1 || rep2.DeduplicatedBlobs != 4 {
		t.Fatalf("Capture 2 expected 1 uploaded / 4 deduplicated, got %d / %d", rep2.UploadedBlobs, rep2.DeduplicatedBlobs)
	}
	if casMissingCalls.Load() != 2 || blobPutCalls.Load() != 8 {
		t.Fatalf("Capture 2 expected 2 total /cas/missing and 8 total PUTs, got %d and %d", casMissingCalls.Load(), blobPutCalls.Load())
	}

	// 3. Restore into a clean CI workspace
	ciWs := filepath.Join(tmp, "ci-ws")
	_ = os.MkdirAll(ciWs, 0o755)
	restoreRep := adapter.Restore(RestoreRequest{
		WorkspaceDir:         ciWs,
		Artifacts:            rep2.Artifacts,
		CurrentCompatibility: compat,
	})
	if len(restoreRep.RestoredArtifacts) != 1 || restoreRep.RestoredFiles != 5 {
		t.Fatalf("unexpected restore report: %+v", restoreRep)
	}
	got, err := os.ReadFile(filepath.Join(ciWs, "app/build/libs/lib-2.jar"))
	if err != nil || string(got) != "payload-2-updated" {
		t.Fatalf("restored file mismatch: %q (%v)", string(got), err)
	}

	// 4. Reject restore on incompatible Java version
	badCompat := compat
	badCompat.JavaMajorVersion = "17"
	badRep := adapter.Restore(RestoreRequest{
		WorkspaceDir:         filepath.Join(tmp, "bad-compat-ws"),
		Artifacts:            rep2.Artifacts,
		CurrentCompatibility: badCompat,
	})
	if len(badRep.RestoredArtifacts) != 0 || !strings.Contains(badRep.DeclinedReasons["app/build/libs"], "INCOMPATIBLE_JAVA_VERSION") {
		t.Fatalf("expected compatibility rejection, got %+v", badRep)
	}

	// 5. Reject malicious manifest trying to write outside owned logical root
	evilManifest := CASFileManifest{
		SchemaVersion: model.SchemaVersionV1,
		LogicalRoot:   "app/build/libs",
		Files: []CASFileEntry{
			{Path: "src/main/Evil.kt", BlobDigest: model.SHA256Bytes([]byte("pwn")), SizeBytes: 3},
		},
	}
	evilBytes, _ := model.CanonicalMarshal(evilManifest)
	evilRef, err := remote.Put(evilBytes)
	if err != nil {
		t.Fatalf("put evil manifest: %v", err)
	}
	evilArt := rep2.Artifacts[0]
	evilArt.BlobDigest = evilRef.Digest
	evilRep := adapter.Restore(RestoreRequest{
		WorkspaceDir:         filepath.Join(tmp, "evil-ws"),
		Artifacts:            []model.StateArtifact{evilArt},
		CurrentCompatibility: compat,
	})
	if len(evilRep.RestoredArtifacts) != 0 || !strings.Contains(evilRep.DeclinedReasons["app/build/libs"], "PROTECTED_SOURCE_COLLISION") {
		t.Fatalf("expected protected source collision rejection, got %+v", evilRep)
	}
}
