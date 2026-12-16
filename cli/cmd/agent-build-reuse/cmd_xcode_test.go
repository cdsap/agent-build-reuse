package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestXcodeCLISubcommands(t *testing.T) {
	ws := t.TempDir()
	_ = os.MkdirAll(filepath.Join(ws, ".build", "debug"), 0o755)
	_ = os.MkdirAll(filepath.Join(ws, ".abr-derived-data", "Build", "Products"), 0o755)

	var out, errBuf bytes.Buffer
	code := executeCLI([]string{"xcode", "info"}, ws, strings.NewReader(""), &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), "SwiftPM paths: .build (quiesced=true)") || !strings.Contains(out.String(), "Xcode DerivedData paths (.abr-derived-data)") {
		t.Fatalf("xcode info unexpected output: code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}

	// Test normalize-mtimes on a git repo
	runGit := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = ws
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(b))
		}
	}
	runGit("init", "-q")
	runGit("config", "user.name", "test")
	runGit("config", "user.email", "test@example.com")
	_ = os.WriteFile(filepath.Join(ws, "Package.swift"), []byte("// swift-tools-version: 5.9\n"), 0o644)
	runGit("add", "Package.swift")
	runGit("commit", "-q", "-m", "init")

	out.Reset()
	errBuf.Reset()
	code = executeCLI([]string{"xcode", "normalize-mtimes"}, ws, strings.NewReader(""), &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), "Normalized Git tracked file mtimes: 1 file(s)") {
		t.Fatalf("xcode normalize-mtimes failed: code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}
}
