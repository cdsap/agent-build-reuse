package hooks

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/gitid"
	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

func initHookTestGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	run("init", "-b", "main")
	run("config", "user.name", "test")
	run("config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "README.md")
	run("commit", "-m", "init")
	return dir
}

func TestGitHookHandlersPreCommitPostCommitAndPrePushLifecycle(t *testing.T) {
	repoDir := initHookTestGitRepo(t)
	stateDir := filepath.Join(repoDir, ".agent-build-reuse")
	h := NewGitHookHandlers(repoDir, stateDir)
	repoID := "org/hooks-demo"
	sessionID := "sess-hooks-1"

	// 1. Pre-commit with no eligible session: best-effort exits 0, strict exits 1.
	resBest := h.HandlePreCommit(sessionID, repoID, "default", []string{":app:compileKotlin"}, PolicyBestEffort)
	if resBest.ExitCode != 0 || !strings.HasPrefix(resBest.Status, "DECLINED:") {
		t.Fatalf("expected best-effort decline exit=0, got %+v", resBest)
	}
	resStrict := h.HandlePreCommit(sessionID, repoID, "default", []string{":app:compileKotlin"}, PolicyStrict)
	if resStrict.ExitCode != 1 || !strings.HasPrefix(resStrict.Status, "DECLINED:") {
		t.Fatalf("expected strict decline exit=1, got %+v", resStrict)
	}

	// 2. Post-commit with no pending candidate is a clean no-op.
	if r := h.HandlePostCommit(PolicyStrict); r.ExitCode != 0 || r.Status != "NO_PENDING_CANDIDATE" {
		t.Fatalf("expected NO_PENDING_CANDIDATE, got %+v", r)
	}

	// 3. Stage a change, record a matching eligible invocation for the staged tree, then run pre-commit -> commit -> post-commit!
	if err := os.WriteFile(filepath.Join(repoDir, "App.kt"), []byte("fun main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "add", "App.kt")
	cmd.Dir = repoDir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git add failed: %v %s", err, string(out))
	}

	id := gitid.NewWorkingTreeIdentity(repoDir)
	stagedState, err := id.ComputeSourceState(nil)
	if err != nil {
		t.Fatal(err)
	}
	stagedTree, err := id.ComputeStagedTreeSHA()
	if err != nil {
		t.Fatal(err)
	}
	stagedState.GitTreeSHA = &stagedTree

	now := time.Now().UTC().Format(time.RFC3339Nano)
	if err := h.Coordinator.JournalStore.SaveInvocation(model.InvocationRecord{
		SchemaVersion: model.SchemaVersionV1,
		Invocation: model.BuildInvocation{
			SchemaVersion:  model.SchemaVersionV1,
			SessionID:      sessionID,
			InvocationID:   "inv-1",
			Sequence:       1,
			RequestedTasks: []string{":app:compileKotlin"},
			SourceBefore:   stagedState,
			SourceAfter:    &stagedState,
			Outcome:        "SUCCEEDED",
			StartedAt:      now,
			FinishedAt:     &now,
		},
		Completed:             true,
		EligibleForCheckpoint: true,
		Tasks: []model.TaskExecution{
			{TaskPath: ":app:compileKotlin", Outcome: "EXECUTED"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	preRes := h.HandlePreCommit(sessionID, repoID, "default", []string{":app:compileKotlin"}, PolicyStrict)
	if preRes.ExitCode != 0 || !strings.HasPrefix(preRes.Status, "CANDIDATE_READY:cp-") {
		t.Fatalf("expected CANDIDATE_READY, got %+v", preRes)
	}

	// Commit the staged change so HEAD tree == stagedTree
	commitCmd := exec.Command("git", "commit", "-m", "add App.kt")
	commitCmd.Dir = repoDir
	if out, err := commitCmd.CombinedOutput(); err != nil {
		t.Fatalf("git commit failed: %v %s", err, string(out))
	}

	postRes := h.HandlePostCommit(PolicyStrict)
	if postRes.ExitCode != 0 || !strings.HasPrefix(postRes.Status, "BOUND:cp-") || len(postRes.BoundCommits) != 1 {
		t.Fatalf("expected BOUND commit, got %+v", postRes)
	}

	// 4. Test invalid pending file + tree mismatch handling on post-commit.
	_ = os.WriteFile(h.PendingFile, []byte("{bad-json"), 0o644)
	if r := h.HandlePostCommit(PolicyStrict); r.ExitCode != 1 || r.Status != "INVALID_PENDING_CANDIDATE" {
		t.Fatalf("expected INVALID_PENDING_CANDIDATE exit=1, got %+v", r)
	}
	badPending, _ := model.CanonicalMarshal(PendingCommitCandidate{
		SchemaVersion: model.SchemaVersionV1,
		RepositoryID:  repoID,
		Namespace:     "default",
		SessionID:     sessionID,
		StagedTreeSHA: strings.Repeat("f", 40),
		CheckpointID:  postRes.BoundCommits[0].CheckpointID,
		CreatedAt:     now,
	})
	_ = os.WriteFile(h.PendingFile, badPending, 0o644)
	if r := h.HandlePostCommit(PolicyBestEffort); r.ExitCode != 0 || r.Status != "TREE_MISMATCH_DECLINED" {
		t.Fatalf("expected TREE_MISMATCH_DECLINED exit=0, got %+v", r)
	}

	// 5. HandlePrePush: bound commit passes, deletion skipped, unknown SHA declined (strict=1, best-effort=0).
	headSHA, err := id.RevParse("HEAD")
	if err != nil {
		t.Fatal(err)
	}
	pushOK := h.HandlePrePush(repoID, "default", []PushRefUpdate{
		{LocalRef: "refs/heads/main", LocalSHA: headSHA},
		{LocalRef: "(delete)", LocalSHA: strings.Repeat("0", 40)},
	}, PolicyStrict)
	if pushOK.ExitCode != 0 || pushOK.Status != "READY" || len(pushOK.BoundCommits) != 1 {
		t.Fatalf("expected READY pre-push, got %+v", pushOK)
	}

	pushMiss := h.HandlePrePush(repoID, "default", []PushRefUpdate{
		{LocalRef: "refs/heads/other", LocalSHA: strings.Repeat("d", 40)},
	}, PolicyStrict)
	if pushMiss.ExitCode != 1 || pushMiss.Status != "PARTIAL_OR_FALLBACK" {
		t.Fatalf("expected strict pre-push failure, got %+v", pushMiss)
	}
}
