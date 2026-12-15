package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTestEvidenceCLICaptureVerifyExport(t *testing.T) {
	ws := t.TempDir()
	junitDir := filepath.Join(ws, "build", "test-results", "test")
	if err := os.MkdirAll(junitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	xmlContent := `<testsuite name="com.example.UnitTest">
		<testcase classname="com.example.UnitTest" name="passes" time="0.12"/>
	</testsuite>`
	if err := os.WriteFile(filepath.Join(junitDir, "TEST-com.example.UnitTest.xml"), []byte(xmlContent), 0o644); err != nil {
		t.Fatal(err)
	}

	evFile := filepath.Join(ws, "ev.json")
	var out, errBuf bytes.Buffer
	code := executeCLI([]string{
		"test-evidence", "capture",
		"--repo", "org/app",
		"--task", ":app:testDemoDebugUnitTest",
		"--junit-dir", junitDir,
		"--signing-secret", "sec-123",
		"--out", evFile,
	}, ws, strings.NewReader(""), &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), "passed=1 signed=true") {
		t.Fatalf("capture failed: code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	code = executeCLI([]string{
		"test-evidence", "verify",
		"--repo", "org/app",
		"--task", ":app:testDemoDebugUnitTest",
		"--in", evFile,
		"--signing-secret", "sec-123",
		"--skip-git-check",
	}, ws, strings.NewReader(""), &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), "mode=REUSE reused=1") {
		t.Fatalf("verify failed: code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}

	initPath := filepath.Join(ws, "reuse.init.gradle.kts")
	out.Reset()
	code = executeCLI([]string{
		"test-evidence", "export-init-script",
		"--repo", "org/app",
		"--task", ":app:testDemoDebugUnitTest",
		"--in", evFile,
		"--signing-secret", "sec-123",
		"--skip-git-check",
		"--out", initPath,
	}, ws, strings.NewReader(""), &out, &errBuf)
	if code != 0 {
		t.Fatalf("export-init-script failed: code=%d err=%q", code, errBuf.String())
	}
	scriptBytes, err := os.ReadFile(initPath)
	if err != nil || !strings.Contains(string(scriptBytes), `"com.example.UnitTest"`) {
		t.Fatalf("unexpected init script: err=%v body=%q", err, string(scriptBytes))
	}
}
