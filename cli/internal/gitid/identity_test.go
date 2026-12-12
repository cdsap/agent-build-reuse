package gitid

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestWorkingTreeIdentityPoliciesStagedAndRacyGitImmunity(t *testing.T) {
	repo := t.TempDir()
	runGit(t, repo, "init")
	runGit(t, repo, "config", "user.email", "test@example.com")
	runGit(t, repo, "config", "user.name", "Test")

	tracked := filepath.Join(repo, "File.kt")
	_ = os.WriteFile(tracked, []byte("val x = 1\n"), 0o644)
	runGit(t, repo, "add", "File.kt")
	runGit(t, repo, "commit", "-m", "init")

	id := NewWorkingTreeIdentity(repo)

	// 1. Clean repo matches HEAD^{tree} and produces deterministic ExternalInputsDigest
	headCommit, err := id.RevParse("HEAD")
	if err != nil || len(headCommit) != 40 {
		t.Fatalf("RevParse(HEAD) = %q %v", headCommit, err)
	}
	headTree, err := id.ComputeCommitTreeSHA("HEAD")
	if err != nil || len(headTree) != 40 {
		t.Fatalf("ComputeCommitTreeSHA = %q %v", headTree, err)
	}
	s1, err := id.ComputeSourceState(map[string]string{"b": "2", "a": "1"})
	if err != nil {
		t.Fatalf("ComputeSourceState 1: %v", err)
	}
	s2, err := id.ComputeSourceState(map[string]string{"a": "1", "b": "2"})
	if err != nil {
		t.Fatalf("ComputeSourceState 2: %v", err)
	}
	if *s1.GitTreeSHA != headTree || *s1.HeadCommitSHA != headCommit {
		t.Fatalf("clean tree/head mismatch: %+v vs tree=%s head=%s", s1, headTree, headCommit)
	}
	if s1.ExternalInputsDigest != s2.ExternalInputsDigest {
		t.Fatalf("external inputs digest not order-independent: %s vs %s", s1.ExternalInputsDigest, s2.ExternalInputsDigest)
	}
	if s1.HasStagedChanges || s1.HasUnstagedChanges || s1.HasUntrackedFiles {
		t.Fatalf("expected clean flags, got %+v", s1)
	}

	// 2. Same-second, same-size racy-git mutation must STILL change GitTreeSHA
	origInfo, err := os.Stat(tracked)
	if err != nil {
		t.Fatalf("stat tracked: %v", err)
	}
	origModTime := origInfo.ModTime()
	// Exact same length (10 bytes): "val x = 1\n" -> "val x = 2\n"
	if err := os.WriteFile(tracked, []byte("val x = 2\n"), 0o644); err != nil {
		t.Fatalf("write racy edit: %v", err)
	}
	if err := os.Chtimes(tracked, origModTime, origModTime); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	racyState, err := id.ComputeSourceState(nil)
	if err != nil {
		t.Fatalf("ComputeSourceState after racy edit: %v", err)
	}
	if *racyState.GitTreeSHA == headTree {
		t.Fatalf("racy-git same-second same-size mutation was NOT detected (tree stayed %s)", headTree)
	}

	// Stage the edit -> staged tree now equals working tree, and HasStagedChanges is true
	runGit(t, repo, "add", "File.kt")
	stagedTree, err := id.ComputeStagedTreeSHA()
	if err != nil {
		t.Fatalf("ComputeStagedTreeSHA: %v", err)
	}
	if stagedTree != *racyState.GitTreeSHA {
		t.Fatalf("stagedTree %s != racy working tree %s", stagedTree, *racyState.GitTreeSHA)
	}
	stagedState, err := id.ComputeSourceState(nil)
	if err != nil || !stagedState.HasStagedChanges || stagedState.HasUnstagedChanges {
		t.Fatalf("unexpected staged flags: %+v %v", stagedState, err)
	}

	// 3. Untracked policies: EXCLUDE vs ALLOWLISTED vs INCLUDE_ALL
	_ = os.WriteFile(filepath.Join(repo, "Allowed.kt"), []byte("val ok = true\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repo, "Ignored.tmp"), []byte("scratch\n"), 0o644)

	id.UntrackedPolicy = "EXCLUDE"
	exclState, err := id.ComputeSourceState(nil)
	if err != nil {
		t.Fatalf("EXCLUDE state: %v", err)
	}
	if *exclState.GitTreeSHA != stagedTree || !exclState.HasUntrackedFiles {
		t.Fatalf("EXCLUDE should ignore untracked files: tree=%s staged=%s flags=%+v", *exclState.GitTreeSHA, stagedTree, exclState)
	}

	id.UntrackedPolicy = "ALLOWLISTED"
	id.UntrackedAllowlist = []string{"Allowed.kt"}
	allowState, err := id.ComputeSourceState(nil)
	if err != nil {
		t.Fatalf("ALLOWLISTED state: %v", err)
	}
	if *allowState.GitTreeSHA == *exclState.GitTreeSHA {
		t.Fatalf("ALLOWLISTED should differ from EXCLUDE")
	}

	id.UntrackedPolicy = "INCLUDE_ALL"
	allState, err := id.ComputeSourceState(nil)
	if err != nil {
		t.Fatalf("INCLUDE_ALL state: %v", err)
	}
	if *allState.GitTreeSHA == *allowState.GitTreeSHA || *allState.GitTreeSHA == *exclState.GitTreeSHA {
		t.Fatalf("INCLUDE_ALL should differ from ALLOWLISTED and EXCLUDE")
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
