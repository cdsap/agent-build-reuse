package projectstate

import (
	"fmt"
	"path"
	"path/filepath"
	"strings"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

const (
	ProfileOutputsOnly             = "outputs-only"
	ProfileIncrementalExperimental = "incremental-experimental"
)

var protectedTopLevel = map[string]bool{
	".git":                true,
	"src":                 true,
	"gradle":              true,
	"gradlew":             true,
	"gradlew.bat":         true,
	"settings.gradle":     true,
	"settings.gradle.kts": true,
	"build.gradle":        true,
	"build.gradle.kts":    true,
	"gradle.properties":   true,
}

// IsHistoryArtifact returns true when an artifact contains Gradle execution/file-hash history
// (which embeds absolute workspace paths and requires matching workspace paths + opt-in flag).
func IsHistoryArtifact(artifact model.StateArtifact) bool {
	return artifact.Kind == "INCREMENTAL_HISTORY_ARCHIVE" ||
		artifact.Kind == "INCREMENTAL_HISTORY_CAS_MANIFEST" ||
		isGradleHistoryPath(artifact.LogicalPath)
}

// CheckArtifactCompatibility evaluates whether a captured StateArtifact is safe to restore
// on the target runner environment. Returns "" when compatible, or a machine-readable reason.
func CheckArtifactCompatibility(
	artifact model.StateArtifact,
	current model.CompatibilityRequirements,
	currentWorkspaceDigest string,
	allowExperimentalHistory bool,
) string {
	req := artifact.Compatibility
	isHist := IsHistoryArtifact(artifact)
	strictProfile := isHist || artifact.Profile == ProfileIncrementalExperimental

	if strictProfile && !allowExperimentalHistory {
		return "EXPERIMENTAL_HISTORY_NOT_ENABLED"
	}
	if req.OSFamily != current.OSFamily || req.OSArch != current.OSArch {
		return fmt.Sprintf("INCOMPATIBLE_OS_ARCH: expected=%s/%s actual=%s/%s", req.OSFamily, req.OSArch, current.OSFamily, current.OSArch)
	}
	if req.ExtraEnvironmentDigest != nil && (current.ExtraEnvironmentDigest == nil || *req.ExtraEnvironmentDigest != *current.ExtraEnvironmentDigest) {
		return "INCOMPATIBLE_ENVIRONMENT_DIGEST"
	}

	reqBS := strings.ToLower(strings.TrimSpace(req.BuildSystem))
	curBS := strings.ToLower(strings.TrimSpace(current.BuildSystem))
	if reqBS == "" {
		reqBS = "gradle"
	}
	if curBS == "" {
		curBS = "gradle"
	}
	if reqBS != curBS {
		return fmt.Sprintf("INCOMPATIBLE_BUILD_SYSTEM: expected=%s actual=%s", reqBS, curBS)
	}

	switch reqBS {
	case "xcode":
		if req.XcodeVersion != "" && req.XcodeVersion != current.XcodeVersion {
			return fmt.Sprintf("INCOMPATIBLE_XCODE_VERSION: expected=%s actual=%s", req.XcodeVersion, current.XcodeVersion)
		}
		if req.XcodeBuild != "" && req.XcodeBuild != current.XcodeBuild {
			return fmt.Sprintf("INCOMPATIBLE_XCODE_BUILD: expected=%s actual=%s", req.XcodeBuild, current.XcodeBuild)
		}
		if req.SwiftVersion != "" && req.SwiftVersion != current.SwiftVersion {
			return fmt.Sprintf("INCOMPATIBLE_SWIFT_VERSION: expected=%s actual=%s", req.SwiftVersion, current.SwiftVersion)
		}
		if req.SDKVersion != "" && req.SDKVersion != current.SDKVersion {
			return fmt.Sprintf("INCOMPATIBLE_SDK_VERSION: expected=%s actual=%s", req.SDKVersion, current.SDKVersion)
		}
		if req.RequiresSameWorkspacePath && (req.WorkspacePathDigest == nil || *req.WorkspacePathDigest != currentWorkspaceDigest) {
			return "INCOMPATIBLE_WORKSPACE_PATH"
		}
		return ""
	case "swiftpm":
		if req.SwiftVersion != "" && req.SwiftVersion != current.SwiftVersion {
			return fmt.Sprintf("INCOMPATIBLE_SWIFT_VERSION: expected=%s actual=%s", req.SwiftVersion, current.SwiftVersion)
		}
		if req.RequiresSameWorkspacePath && (req.WorkspacePathDigest == nil || *req.WorkspacePathDigest != currentWorkspaceDigest) {
			return "INCOMPATIBLE_WORKSPACE_PATH"
		}
		return ""
	case "go", "node":
		if reqBS == "go" && req.GoVersion != current.GoVersion {
			return "INCOMPATIBLE_GO_VERSION"
		}
		if reqBS == "node" && req.NodeVersion != current.NodeVersion {
			return "INCOMPATIBLE_NODE_VERSION"
		}
		if req.RequiresSameWorkspacePath && (req.WorkspacePathDigest == nil || *req.WorkspacePathDigest != currentWorkspaceDigest) {
			return "INCOMPATIBLE_WORKSPACE_PATH"
		}
		return ""
	case "rust":
		if req.RustVersion != "" && req.RustVersion != current.RustVersion {
			return fmt.Sprintf("INCOMPATIBLE_RUST_VERSION: expected=%s actual=%s", req.RustVersion, current.RustVersion)
		}
		if req.CargoVersion != "" && req.CargoVersion != current.CargoVersion {
			return fmt.Sprintf("INCOMPATIBLE_CARGO_VERSION: expected=%s actual=%s", req.CargoVersion, current.CargoVersion)
		}
		if req.RustTarget != "" && req.RustTarget != current.RustTarget {
			return fmt.Sprintf("INCOMPATIBLE_RUST_TARGET: expected=%s actual=%s", req.RustTarget, current.RustTarget)
		}
		if req.RequiresSameWorkspacePath && (req.WorkspacePathDigest == nil || *req.WorkspacePathDigest != currentWorkspaceDigest) {
			return "INCOMPATIBLE_WORKSPACE_PATH"
		}
		return ""
	case "ninja", "cmake":
		if req.CMakeVersion != "" && req.CMakeVersion != current.CMakeVersion {
			return fmt.Sprintf("INCOMPATIBLE_CMAKE_VERSION: expected=%s actual=%s", req.CMakeVersion, current.CMakeVersion)
		}
		if req.NinjaVersion != "" && req.NinjaVersion != current.NinjaVersion {
			return fmt.Sprintf("INCOMPATIBLE_NINJA_VERSION: expected=%s actual=%s", req.NinjaVersion, current.NinjaVersion)
		}
		if req.CompilerVersion != "" && req.CompilerVersion != current.CompilerVersion {
			return fmt.Sprintf("INCOMPATIBLE_COMPILER_VERSION: expected=%s actual=%s", req.CompilerVersion, current.CompilerVersion)
		}
		if req.RequiresSameWorkspacePath && (req.WorkspacePathDigest == nil || *req.WorkspacePathDigest != currentWorkspaceDigest) {
			return "INCOMPATIBLE_WORKSPACE_PATH"
		}
		return ""
	}

	if req.GradleVersion != current.GradleVersion {
		return fmt.Sprintf("INCOMPATIBLE_GRADLE_VERSION: expected=%s actual=%s", req.GradleVersion, current.GradleVersion)
	}
	if req.JavaMajorVersion != current.JavaMajorVersion {
		return fmt.Sprintf("INCOMPATIBLE_JAVA_VERSION: expected=%s actual=%s", req.JavaMajorVersion, current.JavaMajorVersion)
	}
	if strictProfile {
		if req.JavaVendor != current.JavaVendor {
			return fmt.Sprintf("INCOMPATIBLE_JAVA_VENDOR: expected=%s actual=%s", req.JavaVendor, current.JavaVendor)
		}
		if !mapsEqual(req.PluginVersions, current.PluginVersions) {
			return "INCOMPATIBLE_PLUGIN_VERSIONS"
		}
		if req.RequiresSameWorkspacePath && (req.WorkspacePathDigest == nil || *req.WorkspacePathDigest != currentWorkspaceDigest) {
			return "INCOMPATIBLE_WORKSPACE_PATH"
		}
	}
	return ""
}

func isGradleHistoryPath(logicalPath string) bool {
	logicalPath = filesystemPathKey(logicalPath)
	for _, seg := range strings.Split(logicalPath, "/") {
		if seg == ".gradle" {
			return true
		}
	}
	return false
}

func isKotlinIncrementalPath(rel string) bool {
	rel = filesystemPathKey(rel)
	return rel == "build/kotlin" ||
		strings.HasPrefix(rel, "build/kotlin/") ||
		strings.HasSuffix(rel, "/build/kotlin") ||
		strings.Contains(rel, "/build/kotlin/")
}

func isForbiddenRoot(logicalPath, profile string) bool {
	logicalPath = filesystemPathKey(logicalPath)
	if isProtectedSourceRoot(logicalPath) {
		return true
	}
	if strings.Contains(logicalPath, ".gradle/configuration-cache") {
		return true
	}
	if strings.HasPrefix(logicalPath, ".agent-build-reuse") {
		return true
	}
	if profile == ProfileOutputsOnly && isGradleHistoryPath(logicalPath) {
		return true
	}
	return false
}

func isProtectedSourceRoot(logicalPath string) bool {
	logicalPath = filesystemPathKey(logicalPath)
	segs := strings.Split(logicalPath, "/")
	if len(segs) == 0 {
		return true
	}
	if protectedTopLevel[segs[0]] {
		return true
	}
	// Never allow .git injection or secret/key material anywhere, even inside build/.
	for _, seg := range segs {
		if seg == ".git" {
			return true
		}
	}
	if strings.HasSuffix(logicalPath, ".pem") || strings.HasSuffix(logicalPath, ".key") || strings.HasSuffix(logicalPath, ".env") {
		return true
	}

	// Only check segments BEFORE the module/toolchain output root ("build" for Gradle,
	// ".build" for SwiftPM, "Build" or "SourcePackages" for Xcode DerivedData, "target" for Cargo)
	// for source/script roots, so generated/dependency outputs inside build directories are not falsely rejected.
	buildIdx := -1
	for i, seg := range segs {
		if seg == "build" || seg == ".build" || seg == "Build" || seg == filesystemPathKey("SourcePackages") || seg == filesystemPathKey("CompilationCache.noindex") || seg == "target" || seg == "dist" || seg == ".next" || seg == ".turbo" || seg == ".gocache" || seg == filesystemPathKey("CMakeFiles") || strings.HasPrefix(seg, "cmake-build") {
			buildIdx = i
			break
		}
	}
	checkSegs := segs
	checkPath := logicalPath
	if buildIdx >= 0 {
		checkSegs = segs[:buildIdx]
		checkPath = strings.Join(checkSegs, "/")
	}
	for _, seg := range checkSegs {
		if seg == "src" {
			return true
		}
	}
	if strings.HasSuffix(checkPath, ".gradle") || strings.HasSuffix(checkPath, ".gradle.kts") {
		return true
	}
	return false
}

func isExcludedFile(rel string, isHistoryRoot, excludeKotlinIc bool) bool {
	rel = filesystemPathKey(rel)
	name := rel
	if idx := strings.LastIndexByte(rel, '/'); idx >= 0 {
		name = rel[idx+1:]
	}
	if name == "gc.properties" || name == "credentials.json" {
		return true
	}
	if strings.HasSuffix(name, ".pem") || strings.HasSuffix(name, ".key") || strings.HasPrefix(name, ".env") {
		return true
	}
	if strings.Contains(rel, ".gradle/configuration-cache") {
		return true
	}
	// Never capture nested .git metadata inside SwiftPM/Xcode checkouts or transient Xcode caches/logs.
	if strings.Contains(rel, "/.git/") || strings.HasSuffix(rel, "/.git") || rel == ".git" {
		return true
	}
	if strings.Contains(rel, filesystemPathKey("Index.noindex/")) ||
		strings.Contains(rel, filesystemPathKey("ModuleCache.noindex/")) ||
		strings.Contains(rel, filesystemPathKey("SDKStatCaches.noindex/")) ||
		strings.Contains(rel, filesystemPathKey("TextIndex.noindex/")) ||
		strings.Contains(rel, filesystemPathKey("SourcePackages/repositories/")) ||
		strings.HasSuffix(rel, filesystemPathKey("SourcePackages/repositories")) ||
		strings.Contains(rel, filesystemPathKey("/Previews/")) ||
		strings.HasPrefix(rel, filesystemPathKey("Logs/")) || strings.Contains(rel, filesystemPathKey("/Logs/")) {
		return true
	}
	if name == "build.db-wal" || name == "build.db-shm" || name == ".cargo-lock" {
		return true
	}
	if excludeKotlinIc && !isHistoryRoot && isKotlinIncrementalPath(rel) {
		return true
	}
	if !isHistoryRoot && strings.HasSuffix(name, ".lock") {
		return true
	}
	return false
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

// NormalizePathPrefix turns a user-supplied module or relative path filter
// (e.g. ":core:model", "core/model/", "core/model/build") into a clean slash prefix.
func NormalizePathPrefix(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, ":") {
		s = strings.ReplaceAll(strings.TrimLeft(s, ":"), ":", "/")
	}
	s = strings.ReplaceAll(s, "\\", "/")
	return strings.Trim(s, "/")
}

// FilterArtifactsByPrefixes selects only artifacts matching any of prefixes (or Gradle
// history paths when keepGradleHistory is true). When prefixes is empty, all artifacts
// are returned unchanged.
func FilterArtifactsByPrefixes(artifacts []model.StateArtifact, prefixes []string, keepGradleHistory bool) ([]model.StateArtifact, map[string]string) {
	norm := make([]string, 0, len(prefixes))
	for _, p := range prefixes {
		if np := NormalizePathPrefix(p); np != "" {
			norm = append(norm, np)
		}
	}
	if len(norm) == 0 {
		return artifacts, nil
	}
	matched := make([]model.StateArtifact, 0, len(artifacts))
	filteredOut := map[string]string{}
	for _, art := range artifacts {
		lp := strings.Trim(strings.ReplaceAll(art.LogicalPath, "\\", "/"), "/")
		if keepGradleHistory && isGradleHistoryPath(lp) {
			matched = append(matched, art)
			continue
		}
		ok := false
		for _, p := range norm {
			if lp == p || strings.HasPrefix(lp, p+"/") {
				ok = true
				break
			}
		}
		if ok {
			matched = append(matched, art)
		} else {
			filteredOut[art.LogicalPath] = "FILTERED_OUT_BY_PATH_PREFIX"
		}
	}
	return matched, filteredOut
}

// ValidateSafeRelativeSymlink validates that linkTarget is a safe relative symlink whose
// resolved path stays strictly inside ownedLogicalRoot (and never targets protected sources
// like .git or src/). Returns ("") when safe, or a machine-readable rejection reason.
func ValidateSafeRelativeSymlink(ownedLogicalRoot, linkRelPath, linkTarget string) string {
	if linkTarget == "" || strings.ContainsRune(linkTarget, 0) || strings.ContainsAny(linkTarget, `\:`) {
		return "UNSAFE_SYMLINK_TARGET"
	}
	if strings.HasPrefix(linkTarget, "/") || filepath.IsAbs(linkTarget) {
		return "UNSAFE_ABSOLUTE_SYMLINK"
	}
	cleanLink := path.Clean(strings.TrimLeft(linkRelPath, "/"))
	cleanRoot := path.Clean(strings.TrimLeft(ownedLogicalRoot, "/"))
	resolved := path.Clean(path.Join(path.Dir(cleanLink), linkTarget))
	if resolved == "." || resolved == ".." || strings.HasPrefix(resolved, "../") || strings.HasPrefix(resolved, "/") {
		return "UNSAFE_SYMLINK_ESCAPE"
	}
	if _, err := requireValidLogicalPath(resolved); err != nil {
		return "UNSAFE_SYMLINK_ESCAPE"
	}
	if isProtectedSourceRoot(resolved) {
		return "UNSAFE_SYMLINK_PROTECTED_TARGET"
	}
	if resolved != cleanRoot && !strings.HasPrefix(resolved, cleanRoot+"/") {
		return "UNSAFE_SYMLINK_ESCAPE"
	}
	return ""
}
