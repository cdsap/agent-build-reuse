package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLIExecuteVersionUsageAndHooksLifecycle(t *testing.T) {
	dir := t.TempDir()
	runGit := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v %s", args, err, string(out))
		}
	}
	runGit("init", "-b", "main")
	runGit("config", "user.name", "test")
	runGit("config", "user.email", "test@example.com")
	_ = os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello\n"), 0o644)
	runGit("add", "a.txt")
	runGit("commit", "-m", "init")

	var stdout, stderr bytes.Buffer

	// version
	if code := executeCLI([]string{"version"}, dir, strings.NewReader(""), &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "agent-build-reuse") {
		t.Fatalf("version failed: code=%d out=%q", code, stdout.String())
	}

	// unknown command prints usage & exits 1
	stdout.Reset()
	if code := executeCLI([]string{"does-not-exist"}, dir, strings.NewReader(""), &stdout, &stderr); code != 1 || !strings.Contains(stdout.String(), "Usage:") {
		t.Fatalf("unknown command expected exit=1 + usage, got code=%d out=%q", code, stdout.String())
	}

	// hooks install -> pre-commit -> post-commit -> pre-push -> uninstall -> unknown
	stdout.Reset()
	if code := executeCLI([]string{"hooks", "install"}, dir, strings.NewReader(""), &stdout, &stderr); code != 0 {
		t.Fatalf("hooks install failed: code=%d out=%q err=%q", code, stdout.String(), stderr.String())
	}
	stdout.Reset()
	if code := executeCLI([]string{"hooks", "pre-commit"}, dir, strings.NewReader(""), &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "pre-commit:") {
		t.Fatalf("hooks pre-commit failed: code=%d out=%q", code, stdout.String())
	}
	stdout.Reset()
	if code := executeCLI([]string{"hooks", "post-commit"}, dir, strings.NewReader(""), &stdout, &stderr); code != 0 {
		t.Fatalf("hooks post-commit failed: code=%d out=%q err=%q", code, stdout.String(), stderr.String())
	}
	stdout.Reset()
	if code := executeCLI([]string{"hooks", "pre-push", "--repo", "org/test"}, dir, strings.NewReader(""), &stdout, &stderr); code != 0 {
		t.Fatalf("hooks pre-push failed: code=%d out=%q err=%q", code, stdout.String(), stderr.String())
	}
	stdout.Reset()
	if code := executeCLI([]string{"hooks", "uninstall"}, dir, strings.NewReader(""), &stdout, &stderr); code != 0 {
		t.Fatalf("hooks uninstall failed: code=%d out=%q err=%q", code, stdout.String(), stderr.String())
	}
	if code := executeCLI([]string{"hooks", "unknown-sub"}, dir, strings.NewReader(""), &stdout, &stderr); code != 1 {
		t.Fatalf("hooks unknown expected exit=1, got %d", code)
	}
}
