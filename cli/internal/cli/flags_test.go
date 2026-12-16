package cli

import (
	"reflect"
	"testing"
)

func TestFlagHelpersAndTokenResolution(t *testing.T) {
	args := []string{
		"--repo", "org/app",
		"--namespace=ci",
		"--path", "app/build/libs",
		"--path=core/build/libs",
		"--strict",
	}

	if got := FlagValue(args, "--repo"); got != "org/app" {
		t.Fatalf("FlagValue(--repo) = %q", got)
	}
	if got := FlagValue(args, "--namespace"); got != "ci" {
		t.Fatalf("FlagValue(--namespace=) = %q", got)
	}
	if got := FlagValueOr(args, "--missing", "fallback"); got != "fallback" {
		t.Fatalf("FlagValueOr = %q", got)
	}
	if got := FlagValues(args, "--path"); !reflect.DeepEqual(got, []string{"app/build/libs", "core/build/libs"}) {
		t.Fatalf("FlagValues(--path) = %v", got)
	}
	if !HasFlag(args, "--strict") || HasFlag(args, "--dry-run") {
		t.Fatalf("unexpected HasFlag result")
	}

	t.Setenv("ABR_TEST_TOKEN", "env-secret")
	if got := ResolveToken(args, "--token", "ABR_TEST_TOKEN"); got != "env-secret" {
		t.Fatalf("ResolveToken env fallback = %q", got)
	}
	if got := ResolveToken(append(args, "--token", "cli-secret"), "--token", "ABR_TEST_TOKEN"); got != "cli-secret" {
		t.Fatalf("ResolveToken cli precedence = %q", got)
	}

	if got := BearerHeader("tok"); got != "Bearer tok" {
		t.Fatalf("BearerHeader = %q", got)
	}
	if got := BearerHeader("Bearer tok"); got != "Bearer tok" {
		t.Fatalf("BearerHeader passthrough = %q", got)
	}
	if got := BearerHeader("Basic abc"); got != "Basic abc" {
		t.Fatalf("BearerHeader Basic passthrough = %q", got)
	}
	if got := BearerHeader("  "); got != "" {
		t.Fatalf("BearerHeader blank = %q", got)
	}

	compat := CurrentCompatibility([]string{
		"--gradle-version", "9.7.1",
		"--java-major", "21",
		"--java-vendor", "Temurin",
		"--os-family", "linux",
		"--os-arch", "amd64",
	})
	if compat.GradleVersion != "9.7.1" || compat.JavaMajorVersion != "21" || compat.JavaVendor != "Temurin" || compat.OSFamily != "linux" || compat.OSArch != "amd64" {
		t.Fatalf("unexpected compatibility: %+v", compat)
	}
}

func TestGoNodeCompatibilityFlags(t *testing.T) {
	for _, bs := range []string{"go", "node"} {
		for _, selection := range [][]string{{"--build-system", bs}, {"--auto-discover-" + bs}} {
			args := append(selection, "--go-version", "go1.24.0", "--node-version", "v22.0.0")
			compat := CurrentCompatibility(args)
			if compat.BuildSystem != bs || (bs == "go" && compat.GoVersion != "go1.24.0") || (bs == "node" && compat.NodeVersion != "v22.0.0") {
				t.Fatalf("%v: %+v", args, compat)
			}
		}
	}
}
