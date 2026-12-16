package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestHandleRustCLI(t *testing.T) {
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, "target", "debug"), 0o755); err != nil {
		t.Fatal(err)
	}
	var out, errBuf bytes.Buffer
	if code := executeCLI([]string{"rust", "info"}, ws, strings.NewReader(""), &out, &errBuf); code != 0 {
		t.Fatalf("rust info exit=%d stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "Cargo target paths (target): target") {
		t.Fatalf("expected Cargo target discovery in rust info output:\n%s", out.String())
	}

	// Initialize git repo and test rust normalize-mtimes
	if err := os.WriteFile(filepath.Join(ws, "Cargo.toml"), []byte("[package]\nname=\"demo\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-q"},
		{"config", "user.name", "test"},
		{"config", "user.email", "test@example.com"},
		{"add", "Cargo.toml"},
		{"commit", "-q", "-m", "init"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = ws
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, string(b))
		}
	}
	out.Reset()
	errBuf.Reset()
	if code := executeCLI([]string{"rust", "normalize-mtimes"}, ws, strings.NewReader(""), &out, &errBuf); code != 0 {
		t.Fatalf("rust normalize-mtimes exit=%d stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "Normalized Git tracked file mtimes: 1 file(s)") {
		t.Fatalf("unexpected normalize output: %s", out.String())
	}
}
