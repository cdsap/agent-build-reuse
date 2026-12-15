package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInitCLISubcommand(t *testing.T) {
	ws := t.TempDir()
	var out, errBuf bytes.Buffer

	// Default invocation previews dry-run
	code := executeCLI([]string{"init", "--repo", "acme/app", "--remote", "gs://acme-cache"}, ws, strings.NewReader(""), &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), "Selected backend: gcs") || !strings.Contains(out.String(), "Dry-run") {
		t.Fatalf("init dry-run failed: code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}

	// Write workflow + agent guide
	out.Reset()
	errBuf.Reset()
	code = executeCLI([]string{"init", "--repo", "acme/app", "--remote", "https://abr.acme.dev", "--write-ci", "--write-agent-guide"}, ws, strings.NewReader(""), &out, &errBuf)
	if code != 0 {
		t.Fatalf("init write failed: code=%d err=%q", code, errBuf.String())
	}
	if _, err := os.Stat(filepath.Join(ws, ".github", "workflows", "abr-ci.yml")); err != nil {
		t.Fatalf("expected abr-ci.yml created: %v", err)
	}
	if _, err := os.Stat(filepath.Join(ws, "AGENTS.md")); err != nil {
		t.Fatalf("expected AGENTS.md created: %v", err)
	}
}
