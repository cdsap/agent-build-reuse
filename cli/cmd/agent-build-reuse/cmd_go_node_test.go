package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGoNodeCLI(t *testing.T) {
	for _, ecosystem := range []string{"go", "node"} {
		t.Run(ecosystem, func(t *testing.T) {
			ws := t.TempDir()
			t.Setenv("GOCACHE", filepath.Join(ws, ".gocache"))
			root := ".gocache"
			if ecosystem == "node" {
				root = "dist"
			}
			if err := os.MkdirAll(filepath.Join(ws, root), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(ws, root, "output"), []byte("cache"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(ws, "source.txt"), []byte("source"), 0o644); err != nil {
				t.Fatal(err)
			}
			runGit(t, ws, "init", "-q")
			runGit(t, ws, "config", "user.name", "test")
			runGit(t, ws, "config", "user.email", "test@example.com")
			runGit(t, ws, "add", "source.txt")
			runGit(t, ws, "commit", "-qm", "fixture")
			run := func(args ...string) string {
				t.Helper()
				var out, errs bytes.Buffer
				if code := executeCLI(args, ws, strings.NewReader(""), &out, &errs); code != 0 {
					t.Fatalf("%v: %d %s %s", args, code, out.String(), errs.String())
				}
				return out.String()
			}
			if out := run(ecosystem, "info"); !strings.Contains(out, root) {
				t.Fatal(out)
			}
			if out := run(ecosystem, "normalize-mtimes"); !strings.Contains(out, "1 file(s)") {
				t.Fatal(out)
			}
			if out := run("project-state", "capture", "--auto-discover-"+ecosystem, "--publish-checkpoint", "--bind-commit", "HEAD"); !strings.Contains(out, "Captured 1 artifact(s)") {
				t.Fatal(out)
			}
			if err := os.RemoveAll(filepath.Join(ws, root)); err != nil {
				t.Fatal(err)
			}
			source := filepath.Join(ws, "source.txt")
			checkoutTime := time.Now().Add(time.Hour).Truncate(time.Second)
			if err := os.Chtimes(source, checkoutTime, checkoutTime); err != nil {
				t.Fatal(err)
			}
			if out := run("restore", "--build-system", ecosystem); !strings.Contains(out, "restored=true") {
				t.Fatal(out)
			}
			if ecosystem == "node" {
				info, err := os.Stat(source)
				if err != nil || !info.ModTime().Equal(checkoutTime) {
					t.Fatalf("Node restore must preserve source checkout timestamps: %v %v", info, err)
				}
			}
			if b, err := os.ReadFile(filepath.Join(ws, root, "output")); err != nil || string(b) != "cache" {
				t.Fatalf("%q %v", b, err)
			}
		})
	}
}

func TestGoEvidenceCLI(t *testing.T) {
	ws := t.TempDir()
	input := filepath.Join(ws, "tests.json")
	evidence := filepath.Join(ws, "evidence.json")
	data := `{"Action":"start","Package":"example/p"}
{"Action":"run","Package":"example/p","Test":"TestOne"}
{"Action":"pass","Package":"example/p","Test":"TestOne"}
{"Action":"pass","Package":"example/p"}`
	if err := os.WriteFile(input, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) string {
		t.Helper()
		var out, errs bytes.Buffer
		if code := executeCLI(args, ws, strings.NewReader(""), &out, &errs); code != 0 {
			t.Fatalf("%v: %d %s", args, code, errs.String())
		}
		return out.String()
	}
	run("test-evidence", "capture", "--go-test-json", input, "--signing-secret", "test-only-secret", "--out", evidence)
	base := []string{"test-evidence", "export-go-skip-args", "--in", evidence, "--signing-secret", "test-only-secret", "--skip-git-check", "--package", "example/p"}
	if out := run(base...); out != "-skip\n^(TestOne)$\n" {
		t.Fatalf("unexpected argv: %q", out)
	}
	if out := run(append(base, "--force-run")...); out != "" {
		t.Fatalf("force run skipped tests: %q", out)
	}
	if out := run(append(base, "--dry-run")...); out != "" {
		t.Fatalf("dry run skipped tests: %q", out)
	}
	wrong := append([]string{}, base...)
	wrong[5] = "wrong-secret"
	if out := run(wrong...); out != "" {
		t.Fatalf("invalid signature skipped tests: %q", out)
	}
}
