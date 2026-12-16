package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
	commitTime, err := exec.Command("git", "-C", ws, "show", "-s", "--format=%ct", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	tracked := filepath.Join(ws, "Package.swift")
	untracked := filepath.Join(ws, "untracked.swift")
	if err := os.WriteFile(untracked, []byte("// untracked\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	before := time.Unix(1000000000, 0)
	for _, path := range []string{tracked, untracked} {
		if err := os.Chtimes(path, before, before); err != nil {
			t.Fatal(err)
		}
	}

	out.Reset()
	errBuf.Reset()
	code = executeCLI([]string{"xcode", "normalize-mtimes"}, ws, strings.NewReader(""), &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), "Normalized Git tracked file mtimes: 1 file(s)") {
		t.Fatalf("xcode normalize-mtimes failed: code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}
	info, err := os.Stat(tracked)
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(info.ModTime().Unix()); got != strings.TrimSpace(string(commitTime)) {
		t.Fatalf("tracked mtime = %s, want commit time %s", got, commitTime)
	}
	info, err = os.Stat(untracked)
	if err != nil || !info.ModTime().Equal(before) {
		t.Fatalf("untracked mtime changed: info=%v err=%v", info, err)
	}
}

func TestXcodeInfoToolchainAndDerivedData(t *testing.T) {
	ws := t.TempDir()
	tools := t.TempDir()
	for name, body := range map[string]string{
		"xcodebuild": `#!/bin/sh
case "$1" in
  -version) printf 'Xcode 16.2\nBuild version 16C5032a\n';;
  -showsdks) printf 'iOS Simulator SDKs:\n\tiOS 18.2 -sdk iphonesimulator18.2\nmacOS SDKs:\n\tmacOS 15.2 -sdk macosx15.2\n';;
  *) exit 1;;
esac
`,
		"swift": "#!/bin/sh\nprintf 'Apple Swift version 6.0.3 (swiftlang-test)\\nTarget: arm64-apple-macosx15.0\\n'\n",
	} {
		if err := os.WriteFile(filepath.Join(tools, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", tools)
	for _, path := range []string{"Build/Products", "Build/Intermediates.noindex", "SourcePackages", "Logs", "Index.noindex"} {
		if err := os.MkdirAll(filepath.Join(ws, "DerivedData", path), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var out, errBuf bytes.Buffer
	code := executeCLI([]string{"xcode", "info", "--derived-data-path", "DerivedData"}, ws, strings.NewReader(""), &out, &errBuf)
	if code != 0 {
		t.Fatalf("info failed: %s", errBuf.String())
	}
	for _, want := range []string{
		"Xcode: version=16.2 build=16C5032a",
		"Swift: version=6.0.3",
		"SDKs: iphonesimulator18.2, macosx15.2",
		"Xcode DerivedData paths (DerivedData): DerivedData/Build/Intermediates.noindex, DerivedData/Build/Products, DerivedData/SourcePackages (quiesced=true)",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in %q", want, out.String())
		}
	}
	if strings.Contains(out.String(), "DerivedData/Logs") || strings.Contains(out.String(), "DerivedData/Index.noindex") {
		t.Fatalf("non-reusable paths included: %s", out.String())
	}
	if err := os.WriteFile(filepath.Join(ws, "DerivedData", "Build", "build.db-wal"), []byte("active"), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	code = executeCLI([]string{"xcode", "info", "--derived-data-path", "DerivedData"}, ws, strings.NewReader(""), &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), "quiesced=false") {
		t.Fatalf("active DerivedData not reported: code=%d out=%q", code, out.String())
	}
}
