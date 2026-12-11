package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCliVersionSessionAndAgentEvent(t *testing.T) {
	var out, errBuf bytes.Buffer
	code := executeCLI([]string{"version"}, t.TempDir(), nil, &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), "agent-build-reuse") || !strings.Contains(out.String(), "schema v1") {
		t.Fatalf("unexpected version output (code=%d): %q", code, out.String())
	}

	repo := t.TempDir()
	runGit(t, repo, "init")
	runGit(t, repo, "config", "user.email", "test@example.com")
	runGit(t, repo, "config", "user.name", "Test")
	_ = os.WriteFile(filepath.Join(repo, "A.txt"), []byte("hello\n"), 0o644)
	runGit(t, repo, "add", "A.txt")
	runGit(t, repo, "commit", "-m", "init")

	out.Reset()
	if code := executeCLI([]string{"session", "start"}, repo, nil, &out, &errBuf); code != 0 {
		t.Fatalf("session start failed: %d %s %s", code, out.String(), errBuf.String())
	}
	if !strings.Contains(out.String(), "Started session ") {
		t.Fatalf("unexpected start output: %q", out.String())
	}

	out.Reset()
	if code := executeCLI([]string{"agent-event", "--adapter", "claude-code", "--event", "STOP"}, repo, nil, &out, &errBuf); code != 0 {
		t.Fatalf("agent-event failed: %d %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "isFinal=false") {
		t.Fatalf("expected isFinal=false, got %q", out.String())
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
