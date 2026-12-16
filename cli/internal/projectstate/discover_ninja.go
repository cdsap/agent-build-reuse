package projectstate

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// DiscoverNinjaPaths discovers a workspace-relative CMake/Ninja build directory (default: "build")
// containing build.ninja and returns it for safe project-state capture.
func DiscoverNinjaPaths(wsDir, buildRel string) ([]string, error) {
	wsAbs, err := filepath.Abs(wsDir)
	if err != nil {
		return nil, err
	}
	rel := filepath.ToSlash(strings.Trim(strings.TrimSpace(buildRel), "/"))
	if rel == "" {
		rel = "build"
	}
	if strings.HasPrefix(rel, "..") || strings.Contains(rel, "/../") || filepath.IsAbs(rel) {
		return nil, fmt.Errorf("ninja build path %q must be relative inside workspace", buildRel)
	}
	buildAbs := filepath.Join(wsAbs, filepath.FromSlash(rel))
	info, err := os.Lstat(buildAbs)
	if err != nil || !info.IsDir() {
		return nil, fmt.Errorf("CMake/Ninja build directory %s not found", buildAbs)
	}
	if _, err := os.Stat(filepath.Join(buildAbs, "build.ninja")); err != nil {
		return nil, fmt.Errorf("build.ninja not found inside %s", buildAbs)
	}
	return []string{rel}, nil
}
