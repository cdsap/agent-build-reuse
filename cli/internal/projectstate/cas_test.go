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
	var casBatchPutCalls atomic.Int32
	var casBatchGetCalls atomic.Int32
	var blobPutCalls atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/cas/missing") {
			casMissingCalls.Add(1)
		}
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/cas/batch-put") {
			casBatchPutCalls.Add(1)
		}
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/cas/batch-get") {
			casBatchGetCalls.Add(1)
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

	// 1. First capture: 1 /cas/missing + 1 compressed /cas/batch-put (all 5 file blobs) + 1 manifest PUT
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
	if casMissingCalls.Load() != 1 || casBatchPutCalls.Load() != 1 || blobPutCalls.Load() != 1 {
		t.Fatalf("Capture 1 expected 1 /cas/missing, 1 /cas/batch-put, 1 manifest PUT, got %d, %d, %d",
			casMissingCalls.Load(), casBatchPutCalls.Load(), blobPutCalls.Load())
	}

	// 2. Modify 1 of 5 files -> second capture sends 1 /cas/missing, 1 /cas/batch-put (1 file), 1 manifest PUT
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
	if casMissingCalls.Load() != 2 || casBatchPutCalls.Load() != 2 || blobPutCalls.Load() != 2 {
		t.Fatalf("Capture 2 expected 2 /cas/missing, 2 /cas/batch-put, 2 manifest PUTs, got %d, %d, %d",
			casMissingCalls.Load(), casBatchPutCalls.Load(), blobPutCalls.Load())
	}

	// 3. Restore into a clean CI workspace via compressed /cas/batch-get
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
	if casBatchGetCalls.Load() != 1 {
		t.Fatalf("expected 1 compressed /cas/batch-get call on restore, got %d", casBatchGetCalls.Load())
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

func TestContentAddressedAdapterConcurrentFanOut(t *testing.T) {
	tmp := t.TempDir()
	repoID := "org/cas-concurrent"

	srv := server.NewScopedServer(
		store.NewLocalObjectStore(filepath.Join(tmp, "backing")),
		[]server.ScopedToken{
			{Token: "prod-tok", Subject: "agent", RepositoryID: repoID, Namespace: "default", Roles: []string{server.RoleProducerWrite, server.RoleCIRead}},
		},
		"sec",
	)
	srv.Logger = nil
	httpSrv := httptest.NewServer(srv.Handler())
	defer httpSrv.Close()

	remote, err := store.NewHttpRemoteCheckpointStore(httpSrv.URL, repoID, "default", "prod-tok", "sec")
	if err != nil {
		t.Fatalf("NewHttpRemoteCheckpointStore: %v", err)
	}
	remote.Client = httpSrv.Client()

	ws := filepath.Join(tmp, "ws")
	outDir := filepath.Join(ws, "app/build/classes")
	_ = os.MkdirAll(outDir, 0o755)
	const numFiles = 64
	for i := 0; i < numFiles; i++ {
		_ = os.WriteFile(filepath.Join(outDir, fmt.Sprintf("Class$%03d.class", i)), []byte(fmt.Sprintf("bytecode-%03d", i)), 0o644)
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
	rep1, err := adapter.Capture(CaptureRequest{
		WorkspaceDir:        ws,
		Profile:             ProfileOutputsOnly,
		Compatibility:       compat,
		AllowedLogicalPaths: []string{"app/build/classes"},
	})
	if err != nil || rep1.UploadedBlobs != numFiles || rep1.DeduplicatedBlobs != 0 {
		t.Fatalf("concurrent capture 1 failed: rep=%+v err=%v", rep1, err)
	}

	// Second capture deduplicates all 64 blobs in a single concurrent /cas/missing call
	rep2, err := adapter.Capture(CaptureRequest{
		WorkspaceDir:        ws,
		Profile:             ProfileOutputsOnly,
		Compatibility:       compat,
		AllowedLogicalPaths: []string{"app/build/classes"},
	})
	if err != nil || rep2.UploadedBlobs != 0 || rep2.DeduplicatedBlobs != numFiles {
		t.Fatalf("concurrent capture 2 expected 0 uploaded / %d dedup, got rep=%+v err=%v", numFiles, rep2, err)
	}

	ciWs := filepath.Join(tmp, "ci-ws")
	_ = os.MkdirAll(ciWs, 0o755)
	restoreRep := adapter.Restore(RestoreRequest{
		WorkspaceDir:         ciWs,
		Artifacts:            rep1.Artifacts,
		CurrentCompatibility: compat,
	})
	if len(restoreRep.RestoredArtifacts) != 1 || restoreRep.RestoredFiles != numFiles {
		t.Fatalf("concurrent restore failed: %+v", restoreRep)
	}
	got, err := os.ReadFile(filepath.Join(ciWs, "app/build/classes/Class$063.class"))
	if err != nil || string(got) != "bytecode-063" {
		t.Fatalf("restored file mismatch: %q (%v)", string(got), err)
	}
}
