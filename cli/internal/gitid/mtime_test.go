package gitid

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestNormalizeGitMtimesDeterministicAcrossClone(t *testing.T) {
	srcDir := filepath.Join(t.TempDir(), "src")
	cloneDir := filepath.Join(t.TempDir(), "clone")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}

	runGit := func(dir string, extraEnv []string, args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), extraEnv...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}

	runGit(srcDir, nil, "init", "-q")
	runGit(srcDir, nil, "config", "user.name", "test")
	runGit(srcDir, nil, "config", "user.email", "test@example.com")

	t1 := time.Date(2025, 1, 10, 12, 0, 0, 0, time.UTC)
	t2 := time.Date(2025, 6, 15, 15, 30, 0, 0, time.UTC)

	_ = os.WriteFile(filepath.Join(srcDir, "a.swift"), []byte("let a = 1\n"), 0o644)
	runGit(srcDir, nil, "add", "a.swift")
	runGit(srcDir, []string{"GIT_COMMITTER_DATE=" + t1.Format(time.RFC3339), "GIT_AUTHOR_DATE=" + t1.Format(time.RFC3339)}, "commit", "-q", "-m", "commit 1")

	_ = os.WriteFile(filepath.Join(srcDir, "b.swift"), []byte("let b = 2\n"), 0o644)
	runGit(srcDir, nil, "add", "b.swift")
	runGit(srcDir, []string{"GIT_COMMITTER_DATE=" + t2.Format(time.RFC3339), "GIT_AUTHOR_DATE=" + t2.Format(time.RFC3339)}, "commit", "-q", "-m", "commit 2")

	// Fresh clone sets all file mtimes to "now" (2026)
	runGit(filepath.Dir(cloneDir), nil, "clone", "-q", srcDir, cloneDir)

	updated, err := NormalizeGitMtimes(cloneDir)
	if err != nil {
		t.Fatalf("NormalizeGitMtimes: %v", err)
	}
	if updated != 2 {
		t.Fatalf("expected 2 files normalized, got %d", updated)
	}

	infoA, err := os.Stat(filepath.Join(cloneDir, "a.swift"))
	if err != nil {
		t.Fatal(err)
	}
	infoB, err := os.Stat(filepath.Join(cloneDir, "b.swift"))
	if err != nil {
		t.Fatal(err)
	}
	if !infoA.ModTime().UTC().Equal(t1) {
		t.Fatalf("expected a.swift mtime=%v, got %v", t1, infoA.ModTime().UTC())
	}
	if !infoB.ModTime().UTC().Equal(t2) {
		t.Fatalf("expected b.swift mtime=%v, got %v", t2, infoB.ModTime().UTC())
	}
}
