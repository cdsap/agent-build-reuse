package restore

import (
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/projectstate"
	"github.com/cdsap/agent-build-reuse/cli/internal/server"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

func runGitHelper(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func TestAncestorFallbackHitsMergeSecondParentAndLinearAncestors(t *testing.T) {
	ws := t.TempDir()
	runGitHelper(t, ws, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(ws, "base.txt"), []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitHelper(t, ws, "add", "base.txt")
	runGitHelper(t, ws, "commit", "-m", "base")

	// Create PR branch and publish agent checkpoint on PR head.
	runGitHelper(t, ws, "checkout", "-b", "feat-pr")
	if err := os.WriteFile(filepath.Join(ws, "feature.txt"), []byte("pr-code"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitHelper(t, ws, "add", "feature.txt")
	runGitHelper(t, ws, "commit", "-m", "pr head")
	prHeadSHA := runGitHelper(t, ws, "rev-parse", "HEAD")

	outFile := filepath.Join(ws, "app/build/out.txt")
	if err := os.MkdirAll(filepath.Dir(outFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outFile, []byte("compiled-from-pr"), 0o644); err != nil {
		t.Fatal(err)
	}

	localStore := store.NewLocalFileStore(t.TempDir())
	compat := model.CompatibilityRequirements{
		GradleVersion:    "9.7.1",
		JavaMajorVersion: "23",
		JavaVendor:       "Temurin",
		OSFamily:         "linux",
		OSArch:           "amd64",
	}
	capRep, err := projectstate.NewArchiveProjectStateAdapter(localStore).Capture(projectstate.CaptureRequest{
		WorkspaceDir:        ws,
		Profile:             projectstate.ProfileOutputsOnly,
		Compatibility:       compat,
		AllowedLogicalPaths: []string{"app/build"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := projectstate.PublishCapturedCheckpoint(localStore, projectstate.PublishOptions{
		WorkspaceDir:  ws,
		RepositoryID:  "org/pr-demo",
		Namespace:     "default",
		Profile:       projectstate.ProfileOutputsOnly,
		Artifacts:     capRep.Artifacts,
		BindCommitRef: "HEAD",
	}); err != nil {
		t.Fatal(err)
	}

	// Simulate GitHub Actions pull_request synthetic merge commit (main advances + merges feat-pr as HEAD^2).
	_ = os.RemoveAll(filepath.Join(ws, "app/build"))
	runGitHelper(t, ws, "checkout", "main")
	if err := os.WriteFile(filepath.Join(ws, "main-only.txt"), []byte("upstream"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitHelper(t, ws, "add", "main-only.txt")
	runGitHelper(t, ws, "commit", "-m", "main advance")
	runGitHelper(t, ws, "merge", "--no-ff", "feat-pr", "-m", "synthetic PR merge")

	coord := NewCiRestoreCoordinator(ws, localStore, localStore, localStore)

	// 1. Default (FallbackAncestors=0): strict exact match misses merge commit safely.
	strictRes := coord.RestoreForCheckedOutCommit(CiRestoreOptions{
		RepositoryID:  "org/pr-demo",
		Namespace:     "default",
		CommitRef:     "HEAD",
		Profile:       projectstate.ProfileOutputsOnly,
		Compatibility: compat,
	})
	if strictRes.Restored || !strictRes.FallbackToNormalBuild || strictRes.Reason != "NO_CHECKPOINT_BINDING" {
		t.Fatalf("expected strict exact-match miss on merge commit, got: %+v", strictRes)
	}

	// 2. FallbackAncestors=3: discovers HEAD^2 (prHeadSHA) and restores cleanly!
	mergeRes := coord.RestoreForCheckedOutCommit(CiRestoreOptions{
		RepositoryID:      "org/pr-demo",
		Namespace:         "default",
		CommitRef:         "HEAD",
		Profile:           projectstate.ProfileOutputsOnly,
		Compatibility:     compat,
		FallbackAncestors: 3,
	})
	if !mergeRes.Restored || mergeRes.MatchMode != MatchModeAncestorFallback || mergeRes.MatchedCommitSHA != prHeadSHA {
		t.Fatalf("expected ANCESTOR_FALLBACK match on prHeadSHA %s, got: %+v", prHeadSHA, mergeRes)
	}
	got, err := os.ReadFile(outFile)
	if err != nil || string(got) != "compiled-from-pr" {
		t.Fatalf("expected restored artifact from PR head, got=%q err=%v", string(got), err)
	}

	// 3. Linear +2 commits on top of feat-pr: depth=1 misses, depth=3 hits!
	_ = os.RemoveAll(filepath.Join(ws, "app/build"))
	runGitHelper(t, ws, "checkout", "feat-pr")
	for _, msg := range []string{"followup-1", "followup-2"} {
		if err := os.WriteFile(filepath.Join(ws, msg+".txt"), []byte(msg), 0o644); err != nil {
			t.Fatal(err)
		}
		runGitHelper(t, ws, "add", msg+".txt")
		runGitHelper(t, ws, "commit", "-m", msg)
	}
	missDepth := coord.RestoreForCheckedOutCommit(CiRestoreOptions{
		RepositoryID:      "org/pr-demo",
		Namespace:         "default",
		CommitRef:         "HEAD",
		Profile:           projectstate.ProfileOutputsOnly,
		Compatibility:     compat,
		FallbackAncestors: 1,
	})
	if missDepth.Restored {
		t.Fatalf("expected depth=1 to miss checkpoint 2 commits back, got: %+v", missDepth)
	}
	hitDepth := coord.RestoreForCheckedOutCommit(CiRestoreOptions{
		RepositoryID:      "org/pr-demo",
		Namespace:         "default",
		CommitRef:         "HEAD",
		Profile:           projectstate.ProfileOutputsOnly,
		Compatibility:     compat,
		FallbackAncestors: 3,
	})
	if !hitDepth.Restored || hitDepth.MatchedCommitSHA != prHeadSHA {
		t.Fatalf("expected depth=3 to hit prHeadSHA, got: %+v", hitDepth)
	}
}

func TestAncestorFallbackRejectsUntrustedSignature(t *testing.T) {
	ws := t.TempDir()
	runGitHelper(t, ws, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(ws, "a.txt"), []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitHelper(t, ws, "add", "a.txt")
	runGitHelper(t, ws, "commit", "-m", "c1")

	outFile := filepath.Join(ws, "app/build/out.txt")
	if err := os.MkdirAll(filepath.Dir(outFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outFile, []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}

	repoID := "org/sec-demo"
	srv := server.NewScopedServer(
		store.NewLocalObjectStore(t.TempDir()),
		[]server.ScopedToken{
			{Token: "prod", Subject: "agent", RepositoryID: repoID, Namespace: "default", Roles: []string{server.RoleProducerWrite, server.RolePromoterBind, server.RoleCIRead}},
			{Token: "ci", Subject: "ci", RepositoryID: repoID, Namespace: "default", Roles: []string{server.RoleCIRead}},
		},
		"real-secret",
	)
	srv.Logger = nil
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	prodStore, err := store.NewHttpRemoteCheckpointStore(ts.URL, repoID, "default", "prod", "real-secret")
	if err != nil {
		t.Fatal(err)
	}
	compat := model.CompatibilityRequirements{
		GradleVersion:    "9.7.1",
		JavaMajorVersion: "23",
		JavaVendor:       "Temurin",
		OSFamily:         "linux",
		OSArch:           "amd64",
	}
	capRep, err := projectstate.NewArchiveProjectStateAdapter(prodStore).Capture(projectstate.CaptureRequest{
		WorkspaceDir:        ws,
		Profile:             projectstate.ProfileOutputsOnly,
		Compatibility:       compat,
		AllowedLogicalPaths: []string{"app/build"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := projectstate.PublishCapturedCheckpoint(prodStore, projectstate.PublishOptions{
		WorkspaceDir:  ws,
		RepositoryID:  repoID,
		Namespace:     "default",
		Profile:       projectstate.ProfileOutputsOnly,
		Artifacts:     capRep.Artifacts,
		BindCommitRef: "HEAD",
	}); err != nil {
		t.Fatal(err)
	}

	// Add +1 commit so restore must use ancestor fallback, with a WRONG signing secret on CI.
	_ = os.RemoveAll(filepath.Join(ws, "app/build"))
	if err := os.WriteFile(filepath.Join(ws, "b.txt"), []byte("2"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitHelper(t, ws, "add", "b.txt")
	runGitHelper(t, ws, "commit", "-m", "c2")

	coord, err := ForRemote(ws, ts.URL, repoID, "default", "ci", "wrong-secret")
	if err != nil {
		t.Fatal(err)
	}
	res := coord.RestoreForCheckedOutCommit(CiRestoreOptions{
		RepositoryID:      repoID,
		Namespace:         "default",
		CommitRef:         "HEAD",
		Profile:           projectstate.ProfileOutputsOnly,
		Compatibility:     compat,
		FallbackAncestors: 3,
	})
	if res.Restored || !strings.HasPrefix(res.Reason, "UNTRUSTED_MANIFEST:") {
		t.Fatalf("expected UNTRUSTED_MANIFEST rejection on fallback checkpoint, got: %+v", res)
	}
}
