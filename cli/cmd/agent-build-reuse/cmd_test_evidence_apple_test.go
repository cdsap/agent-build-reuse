package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLIAppleTestEvidenceRoundTrip(t *testing.T) {
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "Package.swift"), []byte("// swift-tools-version: 5.9\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-q"},
		{"config", "user.name", "test"},
		{"config", "user.email", "test@example.com"},
		{"add", "Package.swift"},
		{"commit", "-q", "-m", "init"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = ws
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, string(b))
		}
	}

	xcJSON := `{"testNodes":[{"name":"CoreTests.xctest","nodeType":"Unit test bundle","children":[{"name":"MathTests","nodeType":"Test Suite","children":[{"name":"testAdd()","nodeType":"Test Case","result":"Passed","duration":"0.01s"}]}]}]}`
	jsonPath := filepath.Join(ws, "xcresult.json")
	if err := os.WriteFile(jsonPath, []byte(xcJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	evPath := filepath.Join(ws, ".agent-build-reuse", "apple-evidence.json")

	var out, errBuf bytes.Buffer
	code := executeCLI([]string{
		"test-evidence", "capture",
		"--repo", "acme/app",
		"--namespace", "xcode",
		"--task", "CoreTests",
		"--xcresult-json", jsonPath,
		"--signing-secret", "sec123",
		"--out", evPath,
	}, ws, strings.NewReader(""), &out, &errBuf)
	if code != 0 {
		t.Fatalf("capture exit=%d stderr=%s", code, errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	code = executeCLI([]string{
		"test-evidence", "export-apple-skip-args",
		"--repo", "acme/app",
		"--namespace", "xcode",
		"--task", "CoreTests",
		"--in", evPath,
		"--signing-secret", "sec123",
		"--format", "xcodebuild",
	}, ws, strings.NewReader(""), &out, &errBuf)
	if code != 0 {
		t.Fatalf("export-apple-skip-args (xcodebuild) exit=%d stderr=%s", code, errBuf.String())
	}
	if got := strings.TrimSpace(out.String()); got != "-skip-testing:CoreTests/MathTests" {
		t.Fatalf("got %q want -skip-testing:CoreTests/MathTests", got)
	}

	out.Reset()
	errBuf.Reset()
	code = executeCLI([]string{
		"test-evidence", "export-apple-skip-args",
		"--repo", "acme/app",
		"--namespace", "xcode",
		"--task", "CoreTests",
		"--in", evPath,
		"--signing-secret", "sec123",
		"--format", "swift-test",
	}, ws, strings.NewReader(""), &out, &errBuf)
	if code != 0 {
		t.Fatalf("export-apple-skip-args (swift-test) exit=%d stderr=%s", code, errBuf.String())
	}
	if got := strings.TrimSpace(out.String()); got != "--skip CoreTests.MathTests" {
		t.Fatalf("got %q want --skip CoreTests.MathTests", got)
	}
}
