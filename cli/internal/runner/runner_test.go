package runner

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

func TestArgumentRedaction(t *testing.T) {
	args := []string{
		"./gradlew",
		"assemble",
		"-PsigningPassword=super-secret",
		"--token",
		"ghp_123456",
		"-PcacheUrl=https://user:pass@cache.example.com/v1",
	}
	got := RedactArguments(args)
	if got[2] != "-PsigningPassword=<REDACTED>" {
		t.Fatalf("expected password redacted, got %q", got[2])
	}
	if got[4] != "<REDACTED>" {
		t.Fatalf("expected token value redacted, got %q", got[4])
	}
	if got[5] != "-PcacheUrl=https://<REDACTED>:<REDACTED>@cache.example.com/v1" {
		t.Fatalf("expected URL credentials redacted, got %q", got[5])
	}
}

func TestInvocationRunnerDetectsRacySameSizeMutationDuringBuild(t *testing.T) {
	repo := t.TempDir()
	runGit(t, repo, "init")
	runGit(t, repo, "config", "user.email", "test@example.com")
	runGit(t, repo, "config", "user.name", "Test")
	target := filepath.Join(repo, "App.txt")
	if err := os.WriteFile(target, []byte("initial\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "add", "App.txt")
	runGit(t, repo, "commit", "-m", "init")

	jStore := store.NewFileInvocationJournalStore(filepath.Join(repo, ".agent-build-reuse", "journal"))
	r := NewInvocationRunner(repo, jStore)

	// 1. Clean command -> eligible
	okRes, err := r.Run("sess-1", []string{"sh", "-c", "exit 0"}, nil, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if okRes.ExitCode != 0 || !okRes.Record.EligibleForCheckpoint {
		t.Fatalf("expected eligible run, got exit=%d eligible=%v", okRes.ExitCode, okRes.Record.EligibleForCheckpoint)
	}

	// 2. Same-size, same-second racy-git mutation during build ("initial\n" -> "mutated\n", both 8 bytes) -> ineligible!
	mutRes, err := r.Run("sess-1", []string{"sh", "-c", "printf 'mutated\\n' > App.txt"}, nil, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if mutRes.Record.EligibleForCheckpoint {
		t.Fatal("expected same-size racy mutation during build to be marked ineligible")
	}
	if mutRes.Record.IneligibilityReason == nil || *mutRes.Record.IneligibilityReason != "SOURCE_CHANGED_DURING_BUILD" {
		t.Fatalf("unexpected reason: %v", mutRes.Record.IneligibilityReason)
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
