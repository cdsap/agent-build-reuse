package projectstate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

func TestDiscoverXcodeAndSwiftPMPathsAndQuiescence(t *testing.T) {
	ws := t.TempDir()

	// SwiftPM discovery
	if err := os.MkdirAll(filepath.Join(ws, ".build", "arm64-apple-macosx", "debug"), 0o755); err != nil {
		t.Fatal(err)
	}
	spmPaths, err := DiscoverSwiftPMPaths(ws)
	if err != nil || len(spmPaths) != 1 || spmPaths[0] != ".build" {
		t.Fatalf("DiscoverSwiftPMPaths: paths=%v err=%v", spmPaths, err)
	}

	// Xcode DerivedData discovery skips Logs/Index.noindex/ModuleCache.noindex
	dd := filepath.Join(ws, ".abr-derived-data")
	for _, sub := range []string{
		"Build/Products/Debug",
		"Build/Intermediates.noindex/XCBuildData",
		"SourcePackages/artifacts",
		"Index.noindex/DataStore",
		"Logs/Build",
		"ModuleCache.noindex",
	} {
		if err := os.MkdirAll(filepath.Join(dd, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	xcPaths, err := DiscoverXcodePaths(ws, ".abr-derived-data")
	if err != nil {
		t.Fatalf("DiscoverXcodePaths: %v", err)
	}
	if len(xcPaths) != 3 {
		t.Fatalf("expected 3 reusable Xcode dirs, got %v", xcPaths)
	}

	// Path traversal rejected
	if _, err := DiscoverXcodePaths(ws, "../outside"); err == nil {
		t.Fatal("expected path traversal rejection")
	}

	// Quiescence passes with empty WAL, fails with non-empty WAL
	walPath := filepath.Join(dd, "Build", "Intermediates.noindex", "XCBuildData", "build.db-wal")
	_ = os.WriteFile(walPath, nil, 0o644)
	if err := CheckXcodeQuiescence(dd); err != nil {
		t.Fatalf("empty WAL should pass quiescence: %v", err)
	}
	_ = os.WriteFile(walPath, []byte("uncheckpointed-wal-pages"), 0o644)
	if err := CheckXcodeQuiescence(dd); err == nil || !strings.Contains(err.Error(), "build.db-wal") {
		t.Fatalf("expected active WAL quiescence failure, got %v", err)
	}
}

func TestXcodeAndSwiftPMCompatibilityChecks(t *testing.T) {
	wsDigest := model.SHA256String("/tmp/abr-workspace/ios-app")
	xcArt := model.StateArtifact{
		Kind:        "OUTPUT_ARCHIVE",
		Profile:     ProfileOutputsOnly,
		LogicalPath: ".abr-derived-data/Build/Products",
		Compatibility: model.CompatibilityRequirements{
			BuildSystem:               "xcode",
			XcodeVersion:              "16.2",
			XcodeBuild:                "16C5032a",
			SwiftVersion:              "6.0.3",
			SDKVersion:                "iphonesimulator18.2",
			OSFamily:                  "mac",
			OSArch:                    "aarch64",
			RequiresSameWorkspacePath: true,
			WorkspacePathDigest:       &wsDigest,
		},
	}

	// Exact match passes
	if reason := CheckArtifactCompatibility(xcArt, xcArt.Compatibility, wsDigest, false); reason != "" {
		t.Fatalf("expected exact Xcode match, got %q", reason)
	}

	// Xcode build mismatch fails
	diffBuild := xcArt.Compatibility
	diffBuild.XcodeBuild = "16D100"
	if reason := CheckArtifactCompatibility(xcArt, diffBuild, wsDigest, false); !strings.Contains(reason, "INCOMPATIBLE_XCODE_BUILD") {
		t.Fatalf("expected INCOMPATIBLE_XCODE_BUILD, got %q", reason)
	}

	// Build system mismatch (gradle vs xcode) fails
	gradleCompat := model.CompatibilityRequirements{OSFamily: "mac", OSArch: "aarch64", GradleVersion: "9.7.1", JavaMajorVersion: "21"}
	if reason := CheckArtifactCompatibility(xcArt, gradleCompat, wsDigest, false); !strings.Contains(reason, "INCOMPATIBLE_BUILD_SYSTEM") {
		t.Fatalf("expected INCOMPATIBLE_BUILD_SYSTEM, got %q", reason)
	}

	// SwiftPM compatibility check
	spmArt := model.StateArtifact{
		Kind:        "OUTPUT_ARCHIVE",
		Profile:     ProfileOutputsOnly,
		LogicalPath: ".build",
		Compatibility: model.CompatibilityRequirements{
			BuildSystem:  "swiftpm",
			SwiftVersion: "6.0.3",
			OSFamily:     "mac",
			OSArch:       "aarch64",
		},
	}
	if reason := CheckArtifactCompatibility(spmArt, spmArt.Compatibility, wsDigest, false); reason != "" {
		t.Fatalf("expected exact SwiftPM match, got %q", reason)
	}
	diffSwift := spmArt.Compatibility
	diffSwift.SwiftVersion = "6.1.0"
	if reason := CheckArtifactCompatibility(spmArt, diffSwift, wsDigest, false); !strings.Contains(reason, "INCOMPATIBLE_SWIFT_VERSION") {
		t.Fatalf("expected INCOMPATIBLE_SWIFT_VERSION, got %q", reason)
	}
}

func TestProtectedSourceRootAllowsSwiftPMAndXcodeOutputSubdirs(t *testing.T) {
	allowed := []string{
		".build/arm64-apple-macosx/debug/_InstructionCounter.build/src/counter.c.o",
		".abr-derived-data/SourcePackages/checkouts/swift/site/src/index.html",
		".abr-derived-data/Build/Intermediates.noindex/Target.build/src/gen.swift",
		"app/build/generated/ksp/debug/src/Foo.kt",
	}
	for _, p := range allowed {
		if isProtectedSourceRoot(p) {
			t.Fatalf("expected output subdir %q to be allowed, but was blocked as protected source root", p)
		}
	}

	blocked := []string{
		"src/main/App.swift",
		"Sources/MyMod/src/Foo.swift",
		".build/arm64-apple-macosx/debug/.git/config",
		".abr-derived-data/SourcePackages/checkouts/foo/.git/HEAD",
		".build/secret.pem",
		".abr-derived-data/Build/Products/Debug/signing.key",
	}
	for _, p := range blocked {
		if !isProtectedSourceRoot(p) {
			t.Fatalf("expected sensitive/source path %q to be blocked as protected source root", p)
		}
	}

	// Verify CompilationCache.noindex opt-in discovery and SourcePackages/repositories exclusion.
	ws := t.TempDir()
	_ = os.MkdirAll(filepath.Join(ws, ".abr-derived-data", "Build", "Products"), 0o755)
	_ = os.MkdirAll(filepath.Join(ws, ".abr-derived-data", "CompilationCache.noindex"), 0o755)
	withoutCC, err := DiscoverXcodePathsWithOptions(ws, ".abr-derived-data", false)
	if err != nil || len(withoutCC) != 1 {
		t.Fatalf("expected 1 path without compilation cache, got %v err=%v", withoutCC, err)
	}
	withCC, err := DiscoverXcodePathsWithOptions(ws, ".abr-derived-data", true)
	if err != nil || len(withCC) != 2 {
		t.Fatalf("expected 2 paths with compilation cache, got %v err=%v", withCC, err)
	}
	if !isExcludedFile(".abr-derived-data/SourcePackages/repositories/swift-123/objects/pack/a.pack", false, false) {
		t.Fatalf("expected SourcePackages/repositories to be excluded")
	}
	if isProtectedSourceRoot(".abr-derived-data/CompilationCache.noindex/src/cache.db") {
		t.Fatalf("expected CompilationCache.noindex subdirs to be allowed")
	}
}
