package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Exercise the action's actual shell script without downloads or a macOS host.
func restoreActionScript(t *testing.T, step string) string {
	t.Helper()
	b, err := os.ReadFile("../../../.github/actions/restore-checkpoint/action.yml")
	if err != nil {
		t.Fatal(err)
	}
	_, after, ok := strings.Cut(string(b), "      id: "+step+"\n")
	if !ok {
		t.Fatalf("action step %q missing", step)
	}
	_, after, ok = strings.Cut(after, "      run: |\n")
	if !ok {
		t.Fatal("action script missing")
	}
	var script strings.Builder
	for _, line := range strings.Split(after, "\n") {
		if line != "" && !strings.HasPrefix(line, "        ") {
			break
		}
		script.WriteString(strings.TrimPrefix(line, "        ") + "\n")
	}
	return script.String()
}

func TestRestoreActionReleasePlatformsAndChecksums(t *testing.T) {
	for _, tc := range []struct {
		os, arch, assetArch string
		sha256sum, corrupt  bool
	}{
		{"Darwin", "arm64", "arm64", false, false},
		{"Darwin", "x86_64", "amd64", false, false},
		{"Linux", "x86_64", "amd64", true, false},
		{"Darwin", "arm64", "arm64", false, true},
		{"Linux", "x86_64", "amd64", true, true},
	} {
		t.Run(fmt.Sprintf("%s-%s/sha256sum=%v/corrupt=%v", tc.os, tc.arch, tc.sha256sum, tc.corrupt), func(t *testing.T) {
			dir := t.TempDir()
			binDir := filepath.Join(dir, "tools")
			if err := os.Mkdir(binDir, 0o755); err != nil {
				t.Fatal(err)
			}
			write := func(path, body string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			// Restrict PATH so the macOS cases genuinely have no sha256sum.
			for _, name := range []string{"tr", "mktemp", "rm", "grep", "chmod", "mv", "shasum"} {
				path, err := exec.LookPath(name)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(path, filepath.Join(binDir, name)); err != nil {
					t.Fatal(err)
				}
			}
			write(filepath.Join(binDir, "uname"), fmt.Sprintf("#!/bin/sh\ncase \"$1\" in -s) echo %s;; -m) echo %s;; esac\n", tc.os, tc.arch))
			asset := "agent-build-reuse-" + strings.ToLower(tc.os) + "-" + tc.assetArch
			body := "#!/bin/sh\nexit 0\n"
			write(filepath.Join(dir, asset), body)
			digest := sha256.Sum256([]byte(body))
			write(filepath.Join(dir, "SHA256SUMS.txt"), fmt.Sprintf("%x  %s\n", digest, asset))
			if tc.corrupt {
				write(filepath.Join(dir, asset), body+"# corrupted\n")
			}
			write(filepath.Join(binDir, "curl"), "#!/bin/sh\nurl=$2\nname=${url##*/}\n/bin/cp \"$FIXTURES/$name\" \"$4\"\n")
			if tc.sha256sum {
				shasum, err := exec.LookPath("shasum")
				if err != nil {
					t.Fatal(err)
				}
				// Consume stdin on failure, as a real checksum verifier does.
				write(filepath.Join(binDir, "sha256sum"), fmt.Sprintf("#!/bin/sh\nexec %q -a 256 \"$@\"\n", shasum))
				if err := os.Remove(filepath.Join(binDir, "shasum")); err != nil {
					t.Fatal(err)
				}
				write(filepath.Join(binDir, "shasum"), fmt.Sprintf("#!/bin/sh\necho called > \"$FIXTURES/fallback-called\"\nexec %q \"$@\"\n", shasum))
			}
			outputFile := filepath.Join(dir, "outputs")
			bash, err := exec.LookPath("bash")
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(bash, "-c", restoreActionScript(t, "cli"))
			cmd.Env = append(os.Environ(), "PATH="+binDir, "FIXTURES="+dir, "RUNNER_TEMP="+dir,
				"GITHUB_OUTPUT="+outputFile, "INPUT_CLI_BINARY=", "INPUT_CLI_VERSION=v1.2.3",
				"INPUT_RELEASE_REPO=example/repo", "INPUT_CLI_SOURCE_DIR=")
			out, err := cmd.CombinedOutput()
			if tc.sha256sum {
				if _, statErr := os.Stat(filepath.Join(dir, "fallback-called")); !os.IsNotExist(statErr) {
					t.Fatal("shasum fallback used despite available sha256sum; checksum failure must be final")
				}
			}
			if tc.corrupt {
				if err == nil {
					t.Fatalf("corrupt release accepted: %s", out)
				}
				if _, err := os.Stat(filepath.Join(dir, "agent-build-reuse")); !os.IsNotExist(err) {
					t.Fatal("corrupt binary installed")
				}
				return
			}
			if err != nil {
				t.Fatalf("release resolution: %v\n%s", err, out)
			}
			installed, err := os.ReadFile(filepath.Join(dir, "agent-build-reuse"))
			if err != nil || string(installed) != body {
				t.Fatalf("installed binary = %q, err=%v", installed, err)
			}
			outputs, err := os.ReadFile(outputFile)
			if err != nil || string(outputs) != "bin="+filepath.Join(dir, "agent-build-reuse")+"\n" {
				t.Fatalf("outputs = %q, err=%v", outputs, err)
			}
		})
	}
}

func TestRestoreActionBuildSystemInputs(t *testing.T) {
	for _, buildSystem := range []string{"gradle", "xcode", "swiftpm"} {
		t.Run(buildSystem, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(dir, "abr")
			if err := os.WriteFile(bin, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$ARGUMENTS_FILE\"\necho 'CI restore: restored=true downgraded=false artifacts=3 reason=RESTORED'\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			inputs := map[string]string{
				"ABR_BIN": bin, "ABR_SERVER_URL": "gs://example/checkpoints",
				"INPUT_REPO": "example/app", "INPUT_NS": "default", "INPUT_COMMIT": "HEAD",
				"INPUT_PROFILE": "outputs-only", "INPUT_BUILD_SYSTEM": buildSystem,
				"INPUT_ALLOW_EXP": "false", "INPUT_ON_PATH_MISMATCH": "downgrade-outputs-only",
				"INPUT_NORMALIZE_MTIMES": "true", "INPUT_GRADLE_VER": "9.7.1",
				"INPUT_JAVA_MAJOR": "21", "INPUT_JAVA_VENDOR": "Temurin",
				"INPUT_XCODE_VER": "16.2", "INPUT_XCODE_BUILD": "16C5032a",
				"INPUT_SWIFT_VER": "6.0.3", "INPUT_SDK_VER": "iphonesimulator18.2",
				"INPUT_OS_FAMILY": "mac", "INPUT_OS_ARCH": "aarch64",
				"INPUT_PATH_PREFIXES": "", "INPUT_PATHS_FILE": "", "INPUT_FALLBACK_ANCESTORS": "0",
				"INPUT_FALLBACK_COMMIT": "", "INPUT_LOCAL_CAS_DIR": "", "INPUT_LOCAL_CAS_MAX_BYTES": "0",
				"GITHUB_OUTPUT": filepath.Join(dir, "outputs"), "ARGUMENTS_FILE": filepath.Join(dir, "args"),
			}
			cmd := exec.Command("bash", "-c", restoreActionScript(t, "restore"))
			cmd.Dir = dir
			cmd.Env = os.Environ()
			for key, value := range inputs {
				cmd.Env = append(cmd.Env, key+"="+value)
			}
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("restore script: %v\n%s", err, out)
			}
			args, err := os.ReadFile(inputs["ARGUMENTS_FILE"])
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{
				"restore\n", "--build-system\n" + buildSystem + "\n",
				"--xcode-version\n16.2\n", "--xcode-build\n16C5032a\n",
				"--swift-version\n6.0.3\n", "--sdk-version\niphonesimulator18.2\n",
				"--on-path-mismatch\ndowngrade-outputs-only\n", "--normalize-git-mtimes\n",
				"--os-family\nmac\n", "--os-arch\naarch64\n",
			} {
				if !strings.Contains(string(args), want) {
					t.Errorf("missing argument %q in %q", want, args)
				}
			}
			if got := strings.Contains(string(args), "--gradle-version\n"); got != (buildSystem == "gradle") {
				t.Errorf("Gradle toolchain flags present=%v for %s", got, buildSystem)
			}
			outputs, err := os.ReadFile(inputs["GITHUB_OUTPUT"])
			if err != nil || !strings.Contains(string(outputs), "restored=true\n") || !strings.Contains(string(outputs), "restored_artifacts=3\n") {
				t.Fatalf("outputs = %q, err=%v", outputs, err)
			}
		})
	}
}
