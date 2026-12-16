package projectstate

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// DiscoverSwiftPMPaths discovers Swift Package Manager build artifacts under `.build/`
// (e.g. architecture build dirs, `checkouts`, `artifacts`, `build.db` parent).
func DiscoverSwiftPMPaths(wsDir string) ([]string, error) {
	wsAbs, err := filepath.Abs(wsDir)
	if err != nil {
		return nil, err
	}
	dotBuild := filepath.Join(wsAbs, ".build")
	info, err := os.Lstat(dotBuild)
	if err != nil || !info.IsDir() {
		return nil, fmt.Errorf("SwiftPM .build directory not found in %s", wsAbs)
	}
	return []string{".build"}, nil
}

// DiscoverXcodePaths discovers reusable DerivedData output directories under a workspace-relative
// DerivedData path (e.g. `.abr-derived-data` or `DerivedData`).
// Deliberately excludes huge non-CI directories (Index.noindex, Logs, ModuleCache.noindex, Previews).
func DiscoverXcodePaths(wsDir, derivedDataRel string) ([]string, error) {
	return DiscoverXcodePathsWithOptions(wsDir, derivedDataRel, false)
}

// DiscoverXcodePathsWithOptions discovers reusable DerivedData directories and optionally includes
// Xcode 26's native `CompilationCache.noindex` so ABR and Xcode's Compilation Cache can stack.
func DiscoverXcodePathsWithOptions(wsDir, derivedDataRel string, includeCompilationCache bool) ([]string, error) {
	wsAbs, err := filepath.Abs(wsDir)
	if err != nil {
		return nil, err
	}
	rel := filepath.ToSlash(strings.Trim(strings.TrimSpace(derivedDataRel), "/"))
	if rel == "" {
		rel = ".abr-derived-data"
	}
	if strings.HasPrefix(rel, "..") || strings.Contains(rel, "/../") || filepath.IsAbs(rel) {
		return nil, fmt.Errorf("derived-data path %q must be relative inside workspace", derivedDataRel)
	}
	ddAbs := filepath.Join(wsAbs, filepath.FromSlash(rel))
	info, err := os.Lstat(ddAbs)
	if err != nil || !info.IsDir() {
		return nil, fmt.Errorf("Xcode DerivedData directory %s not found", ddAbs)
	}

	candidates := []string{
		rel + "/Build/Products",
		rel + "/Build/Intermediates.noindex",
		rel + "/SourcePackages",
	}
	if includeCompilationCache {
		candidates = append(candidates, rel+"/CompilationCache.noindex")
	}
	var out []string
	for _, c := range candidates {
		full := filepath.Join(wsAbs, filepath.FromSlash(c))
		if st, err := os.Lstat(full); err == nil && st.IsDir() {
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no reusable Xcode DerivedData subdirectories (Build/Products, Build/Intermediates.noindex, SourcePackages) found under %s", ddAbs)
	}
	sort.Strings(out)
	return out, nil
}

// CheckXcodeQuiescence verifies that no active non-empty SQLite WAL file (`build.db-wal`)
// is present under the target DerivedData or `.build` directory, ensuring `xcodebuild` /
// `SWBBuildService` / `swift-build` is not mid-write during capture.
func CheckXcodeQuiescence(rootDir string) error {
	var activeWALs []string
	err := filepath.WalkDir(rootDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if d.Name() == "build.db-wal" {
			if info, err := d.Info(); err == nil && info.Size() > 0 {
				activeWALs = append(activeWALs, p)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if len(activeWALs) > 0 {
		return fmt.Errorf("active non-empty llbuild WAL detected (wait for xcodebuild/swift-build to finish): %s", strings.Join(activeWALs, ", "))
	}
	return nil
}
