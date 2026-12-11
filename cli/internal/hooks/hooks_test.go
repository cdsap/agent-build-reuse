package hooks

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestGitHooksInstallUninstallPreservesUserHooksAndAgentStopNeverFinal(t *testing.T) {
	repo := t.TempDir()
	runGit(t, repo, "init")
	runGit(t, repo, "config", "user.email", "test@example.com")
	runGit(t, repo, "config", "user.name", "Test")
	_ = os.WriteFile(filepath.Join(repo, "A.txt"), []byte("v1\n"), 0o644)
	runGit(t, repo, "add", "A.txt")
	runGit(t, repo, "commit", "-m", "init")

	// Existing user pre-commit hook
	hooksDir := filepath.Join(repo, ".git", "hooks")
	_ = os.MkdirAll(hooksDir, 0o755)
	userHook := "#!/usr/bin/env sh\necho user-hook\n"
	_ = os.WriteFile(filepath.Join(hooksDir, "pre-commit"), []byte(userHook), 0o755)

	mgr := NewGitHooksManager(repo, "agent-build-reuse")
	installed, err := mgr.Install(nil)
	if err != nil || len(installed) != 3 {
		t.Fatalf("install failed: %v, %v", installed, err)
	}
	backup, err := os.ReadFile(filepath.Join(hooksDir, "pre-commit"+UserBackupSuffix))
	if err != nil || string(backup) != userHook {
		t.Fatalf("expected original user hook backed up, got %q (%v)", string(backup), err)
	}
	managed, _ := os.ReadFile(filepath.Join(hooksDir, "pre-commit"))
	if !strings.Contains(string(managed), ManagedMarker) || !strings.Contains(string(managed), "AGENT_BUILD_REUSE_HOOK_ACTIVE") {
		t.Fatal("managed hook missing marker or recursion guard")
	}

	removed, err := mgr.Uninstall(nil)
	if err != nil || len(removed) != 3 {
		t.Fatalf("uninstall failed: %v, %v", removed, err)
	}
	restored, _ := os.ReadFile(filepath.Join(hooksDir, "pre-commit"))
	if string(restored) != userHook {
		t.Fatalf("expected user hook restored on uninstall, got %q", string(restored))
	}

	// Agent Stop event MUST NEVER mark isFinal = true
	ev, err := NewAgentLifecycleAdapter(repo, "").HandleEvent("codex", "STOP", "sess-1")
	if err != nil {
		t.Fatal(err)
	}
	if ev.IsFinal {
		t.Fatal("agent Stop event must never set isFinal=true")
	}

	// Deletion ref update ignored cleanly
	updates := ParsePushStdinLines([]string{"(delete) " + ZeroSHA + " refs/heads/old abcdef"})
	if len(updates) != 1 || !updates[0].IsDeletion() {
		t.Fatalf("expected deletion update, got %+v", updates)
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
