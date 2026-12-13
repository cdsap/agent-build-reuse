package projectstate

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestDiscoverGradlePathsKotlinAndIncludedBuild(t *testing.T) {
	ws := t.TempDir()
	mustMkdir := func(rel string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(ws, filepath.FromSlash(rel)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite := func(rel, body string) {
		t.Helper()
		p := filepath.Join(ws, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	mustWrite("gradle/wrapper/gradle-wrapper.properties",
		"distributionUrl=https\\://services.gradle.org/distributions/gradle-9.7.1-bin.zip\n")
	mustWrite("settings.gradle.kts", `
pluginManagement {
    includeBuild("build-logic")
}
// include(":commented-out")
include(":app")
include(":core:model", ":core:network")
include(":missing-build-dir")
`)
	mustWrite("build-logic/settings.gradle.kts", `include(":convention")`)

	mustMkdir("app/build")
	mustMkdir("core/model/build")
	mustMkdir("core/network/build")
	mustMkdir("build-logic/convention/build")
	mustMkdir(".gradle/9.7.1/executionHistory")
	mustMkdir(".gradle/9.7.1/fileHashes")
	mustMkdir(".gradle/buildOutputCleanup")
	mustMkdir("build-logic/.gradle/9.7.1/executionHistory")

	// 1. outputs-only excludes .gradle history
	gotOut, ver, err := DiscoverGradlePaths(ws, ProfileOutputsOnly, "")
	if err != nil {
		t.Fatalf("DiscoverGradlePaths failed: %v", err)
	}
	if ver != "9.7.1" {
		t.Fatalf("expected detected Gradle version 9.7.1, got %q", ver)
	}
	wantOut := []string{
		"app/build",
		"build-logic/convention/build",
		"core/model/build",
		"core/network/build",
	}
	if !reflect.DeepEqual(gotOut, wantOut) {
		t.Fatalf("outputs-only mismatch:\ngot:  %v\nwant: %v", gotOut, wantOut)
	}

	// 2. incremental-experimental includes root & build-logic .gradle history
	gotInc, _, err := DiscoverGradlePaths(ws, ProfileIncrementalExperimental, "")
	if err != nil {
		t.Fatalf("DiscoverGradlePaths incremental failed: %v", err)
	}
	wantInc := []string{
		".gradle/9.7.1/executionHistory",
		".gradle/9.7.1/fileHashes",
		".gradle/buildOutputCleanup",
		"app/build",
		"build-logic/.gradle/9.7.1/executionHistory",
		"build-logic/convention/build",
		"core/model/build",
		"core/network/build",
	}
	if !reflect.DeepEqual(gotInc, wantInc) {
		t.Fatalf("incremental-experimental mismatch:\ngot:  %v\nwant: %v", gotInc, wantInc)
	}
}

func TestDiscoverGradlePathsGroovyAndPathsFile(t *testing.T) {
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "settings.gradle"), []byte("include ':lib', ':cli'\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ws, "lib/build"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ws, "cli/build"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, _, err := DiscoverGradlePaths(ws, ProfileOutputsOnly, "9.7.1")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"cli/build", "lib/build"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("groovy settings mismatch: got=%v want=%v", got, want)
	}

	pf := filepath.Join(ws, "paths.txt")
	if err := os.WriteFile(pf, []byte("# comment\n\napp/build\nlib/build\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	lines, err := ReadPathsFile(pf)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(lines, []string{"app/build", "lib/build"}) {
		t.Fatalf("ReadPathsFile mismatch: got=%v", lines)
	}
}
