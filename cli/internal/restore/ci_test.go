package restore

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/gitid"
	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/projectstate"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

func TestCiRestoreRemoteSignedPathGuardAndCostGate(t *testing.T) {
	tmp := t.TempDir()
	repoID := "cdsap/go-ci-demo"
	signingSecret := "go-hmac-secret"

	// Minimal in-memory test HTTP server implementing ScopedHttpCheckpointServer wire contract
	localBacking := store.NewLocalFileStore(filepath.Join(tmp, "server-data"))
	var mu sync.Mutex
	var blobGetCount int
	sigs := map[string]string{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/v1/repos/"), "/")
		if len(parts) < 4 {
			w.WriteHeader(404)
			return
		}
		switch parts[2] {
		case "blobs":
			digest := model.SHA256Prefix + parts[4]
			switch r.Method {
			case http.MethodPut:
				b, _ := io.ReadAll(r.Body)
				_, _ = localBacking.Put(b)
				w.WriteHeader(201)
			case http.MethodGet:
				mu.Lock()
				blobGetCount++
				mu.Unlock()
				b, _ := localBacking.Get(digest)
				if b == nil {
					w.WriteHeader(404)
					return
				}
				w.WriteHeader(200)
				_, _ = w.Write(b)
			}
		case "checkpoints":
			cpID := parts[3]
			switch r.Method {
			case http.MethodPut:
				b, _ := io.ReadAll(r.Body)
				var cp model.Checkpoint
				_ = json.Unmarshal(b, &cp)
				_, _ = localBacking.PublishCheckpoint(cp)
				sigs[cpID] = r.Header.Get(model.SignatureHeader)
				w.WriteHeader(201)
			case http.MethodGet:
				cp, _ := localBacking.ReadCheckpoint(repoID, "default", cpID)
				if cp == nil {
					w.WriteHeader(404)
					return
				}
				b, _ := model.CanonicalMarshal(*cp)
				w.Header().Set(model.SignatureHeader, sigs[cpID])
				w.WriteHeader(200)
				_, _ = w.Write(b)
			}
		case "bindings":
			kind, sha := parts[3], parts[4]
			switch r.Method {
			case http.MethodPut:
				b, _ := io.ReadAll(r.Body)
				var bind model.CommitBinding
				_ = json.Unmarshal(b, &bind)
				_, _ = localBacking.BindCommit(bind, nil)
				w.WriteHeader(201)
			case http.MethodGet:
				var bind *model.CommitBinding
				if kind == "commits" {
					bind, _ = localBacking.FindByCommit(repoID, "default", sha)
				} else {
					bind, _ = localBacking.FindByTree(repoID, "default", sha)
				}
				if bind == nil {
					w.WriteHeader(404)
					return
				}
				b, _ := model.CanonicalMarshal(*bind)
				w.WriteHeader(200)
				_, _ = w.Write(b)
			}
		}
	}))
	defer srv.Close()

	// Producer repo with outputs + quiesced .gradle history
	prodDir := filepath.Join(tmp, "producer-same-path")
	_ = os.MkdirAll(prodDir, 0o755)
	runGit(t, prodDir, "init")
	runGit(t, prodDir, "config", "user.email", "test@example.com")
	runGit(t, prodDir, "config", "user.name", "Test")
	_ = os.WriteFile(filepath.Join(prodDir, "App.txt"), []byte("v1\n"), 0o644)
	runGit(t, prodDir, "add", "App.txt")
	runGit(t, prodDir, "commit", "-m", "init")

	_ = os.MkdirAll(filepath.Join(prodDir, "app/build/libs"), 0o755)
	_ = os.WriteFile(filepath.Join(prodDir, "app/build/libs/app.jar"), bytes.Repeat([]byte{3}, 4096), 0o644)
	histDir := filepath.Join(prodDir, ".gradle/9.7.1/executionHistory")
	_ = os.MkdirAll(histDir, 0o755)
	_ = os.WriteFile(filepath.Join(histDir, "executionHistory.bin"), []byte("hist"), 0o644)
	_ = os.WriteFile(filepath.Join(histDir, "executionHistory.lock"), bytes.Repeat([]byte{1}, 17), 0o644)

	compat := model.CompatibilityRequirements{
		GradleVersion:    "9.7.1",
		JavaMajorVersion: "21",
		JavaVendor:       "Temurin",
		OSFamily:         "linux",
		OSArch:           "amd64",
		PluginVersions:   map[string]string{},
	}

	remoteProd, err := store.NewHttpRemoteCheckpointStore(srv.URL, repoID, "default", "prod-tok", signingSecret)
	if err != nil {
		t.Fatal(err)
	}
	capRep, err := projectstate.NewArchiveProjectStateAdapter(remoteProd).Capture(projectstate.CaptureRequest{
		WorkspaceDir:           prodDir,
		Profile:                projectstate.ProfileIncrementalExperimental,
		Compatibility:          compat,
		AllowedLogicalPaths:    []string{"app/build/libs", ".gradle/9.7.1/executionHistory"},
		RequireQuiescedHistory: true,
	})
	if err != nil || len(capRep.Artifacts) != 2 {
		t.Fatalf("capture failed: err=%v count=%d skipped=%v", err, len(capRep.Artifacts), capRep.SkippedPaths)
	}

	id := gitid.NewWorkingTreeIdentity(prodDir)
	srcState, _ := id.ComputeSourceState(nil)
	commitSHA, _ := id.RevParse("HEAD")

	cp := model.Checkpoint{
		SchemaVersion:         1,
		CheckpointID:          "cp-go-1",
		RepositoryID:          repoID,
		Namespace:             "default",
		SourceState:           srcState,
		SelectedInvocationIDs: []string{"inv-1"},
		RequestedTaskCoverage: []string{":app:assemble"},
		CacheEntries:          []model.CacheEntry{},
		StateArtifacts:        capRep.Artifacts,
		TrustPolicy:           model.TrustPolicy{ProducerType: "trusted-agent", ProducerIdentity: "agent"},
		CreatedAt:             time.Now().UTC().Format(time.RFC3339Nano),
	}
	cpDigest, err := remoteProd.PublishCheckpoint(cp)
	if err != nil {
		t.Fatal(err)
	}
	_, err = remoteProd.BindCommit(model.CommitBinding{
		SchemaVersion:    1,
		RepositoryID:     repoID,
		Namespace:        "default",
		CommitSHA:        commitSHA,
		TreeSHA:          *srcState.GitTreeSHA,
		CheckpointID:     cp.CheckpointID,
		CheckpointDigest: cpDigest,
		Revision:         1,
		PublishedAt:      time.Now().UTC().Format(time.RFC3339Nano),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Different path checkout -> skipped BEFORE any blob GETs!
	diffDir := filepath.Join(tmp, "ci-different-path")
	runGit(t, tmp, "clone", prodDir, diffDir)
	ciCoord, _ := ForRemote(diffDir, srv.URL, repoID, "default", "ci-tok", signingSecret)
	resPath := ciCoord.RestoreForCheckedOutCommit(CiRestoreOptions{
		RepositoryID:             repoID,
		CommitRef:                "HEAD",
		Profile:                  projectstate.ProfileIncrementalExperimental,
		Compatibility:            compat,
		AllowExperimentalHistory: true,
	})
	if resPath.Restored || resPath.Reason != "WORKSPACE_PATH_MISMATCH_SKIPPED_BEFORE_DOWNLOAD" {
		t.Fatalf("expected path mismatch skip before download, got %+v", resPath)
	}
	if blobGetCount != 0 {
		t.Fatalf("expected 0 blob GETs on path mismatch, got %d", blobGetCount)
	}

	// 2. Same path with negative cost/benefit policy -> skipped BEFORE any blob GETs!
	sameCoord, _ := ForRemote(prodDir, srv.URL, repoID, "default", "ci-tok", signingSecret)
	resCost := sameCoord.RestoreForCheckedOutCommit(CiRestoreOptions{
		RepositoryID:             repoID,
		CommitRef:                "HEAD",
		Profile:                  projectstate.ProfileIncrementalExperimental,
		Compatibility:            compat,
		AllowExperimentalHistory: true,
		CostPolicy:               DefaultCostPolicy(100, 500),
	})
	if resCost.Restored || !strings.HasPrefix(resCost.Reason, "COST_BENEFIT_SKIPPED") {
		t.Fatalf("expected COST_BENEFIT_SKIPPED, got %+v", resCost)
	}
	if blobGetCount != 0 {
		t.Fatalf("expected 0 blob GETs on cost skip, got %d", blobGetCount)
	}

	// 3. Same path with positive cost/benefit -> restores both artifacts cleanly!
	resOk := sameCoord.RestoreForCheckedOutCommit(CiRestoreOptions{
		RepositoryID:             repoID,
		CommitRef:                "HEAD",
		Profile:                  projectstate.ProfileIncrementalExperimental,
		Compatibility:            compat,
		AllowExperimentalHistory: true,
		CostPolicy:               DefaultCostPolicy(10_000, 500),
	})
	if !resOk.Restored || resOk.RestoredArtifacts != 2 {
		t.Fatalf("expected 2 restored artifacts, got %+v", resOk)
	}
}

func TestCiRestoreCasHistoryPathMismatchAndRestore(t *testing.T) {
	tmp := t.TempDir()
	localStore := store.NewLocalFileStore(filepath.Join(tmp, "store"))
	repoID := "cdsap/cas-hist"

	prodDir := filepath.Join(tmp, "prod-cas")
	_ = os.MkdirAll(prodDir, 0o755)
	runGit(t, prodDir, "init")
	runGit(t, prodDir, "config", "user.email", "test@example.com")
	runGit(t, prodDir, "config", "user.name", "Test")
	_ = os.WriteFile(filepath.Join(prodDir, "A.kt"), []byte("val a = 1\n"), 0o644)
	runGit(t, prodDir, "add", "A.kt")
	runGit(t, prodDir, "commit", "-m", "init")

	_ = os.MkdirAll(filepath.Join(prodDir, "app/build/libs"), 0o755)
	_ = os.WriteFile(filepath.Join(prodDir, "app/build/libs/app.jar"), []byte("cas-jar"), 0o644)
	histDir := filepath.Join(prodDir, ".gradle/9.7.1/executionHistory")
	_ = os.MkdirAll(histDir, 0o755)
	_ = os.WriteFile(filepath.Join(histDir, "executionHistory.lock"), bytes.Repeat([]byte{1}, 24), 0o644)
	_ = os.WriteFile(filepath.Join(histDir, "executionHistory.bin"), []byte("hist-bin"), 0o644)

	compat := model.CompatibilityRequirements{
		GradleVersion:    "9.7.1",
		JavaMajorVersion: "21",
		JavaVendor:       "Temurin",
		OSFamily:         "linux",
		OSArch:           "amd64",
		PluginVersions:   map[string]string{},
	}

	casRep, err := projectstate.NewContentAddressedAdapter(localStore).Capture(projectstate.CaptureRequest{
		WorkspaceDir:           prodDir,
		Profile:                projectstate.ProfileIncrementalExperimental,
		Compatibility:          compat,
		AllowedLogicalPaths:    []string{"app/build/libs", ".gradle/9.7.1/executionHistory"},
		RequireQuiescedHistory: true,
	})
	if err != nil || len(casRep.Artifacts) != 2 {
		t.Fatalf("CAS capture failed: rep=%+v err=%v", casRep, err)
	}
	if _, err := projectstate.PublishCapturedCheckpoint(localStore, projectstate.PublishOptions{
		WorkspaceDir:  prodDir,
		RepositoryID:  repoID,
		Namespace:     "default",
		Profile:       projectstate.ProfileIncrementalExperimental,
		Artifacts:     casRep.Artifacts,
		BindCommitRef: "HEAD",
	}); err != nil {
		t.Fatalf("PublishCapturedCheckpoint: %v", err)
	}

	// Different workspace path skips INCREMENTAL_HISTORY_CAS_MANIFEST before download
	otherDir := filepath.Join(tmp, "other-ci-path")
	runGit(t, tmp, "clone", prodDir, otherDir)
	otherCoord := NewCiRestoreCoordinator(otherDir, localStore, localStore, localStore)
	resSkip := otherCoord.RestoreForCheckedOutCommit(CiRestoreOptions{
		RepositoryID:             repoID,
		CommitRef:                "HEAD",
		Profile:                  projectstate.ProfileIncrementalExperimental,
		Compatibility:            compat,
		AllowExperimentalHistory: true,
	})
	if resSkip.Restored || resSkip.Reason != "WORKSPACE_PATH_MISMATCH_SKIPPED_BEFORE_DOWNLOAD" {
		t.Fatalf("expected CAS history path mismatch skip, got %+v", resSkip)
	}

	// Same path wipes outputs + history and restores both CAS artifacts cleanly
	_ = os.RemoveAll(filepath.Join(prodDir, "app"))
	_ = os.RemoveAll(filepath.Join(prodDir, ".gradle"))
	sameCoord := NewCiRestoreCoordinator(prodDir, localStore, localStore, localStore)
	resOk := sameCoord.RestoreForCheckedOutCommit(CiRestoreOptions{
		RepositoryID:             repoID,
		CommitRef:                "HEAD",
		Profile:                  projectstate.ProfileIncrementalExperimental,
		Compatibility:            compat,
		AllowExperimentalHistory: true,
	})
	if !resOk.Restored || resOk.RestoredArtifacts != 2 {
		t.Fatalf("expected 2 CAS artifacts restored, got %+v", resOk)
	}
	if b, err := os.ReadFile(filepath.Join(prodDir, "app/build/libs/app.jar")); err != nil || string(b) != "cas-jar" {
		t.Fatalf("restored CAS jar mismatch: %q %v", string(b), err)
	}
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
}
