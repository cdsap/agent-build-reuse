package projectstate

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// DiscoverRustPaths discovers reusable Cargo build output roots under a workspace-relative
// target directory (default: "target").
func DiscoverRustPaths(wsDir, targetRel string) ([]string, error) {
	wsAbs, err := filepath.Abs(wsDir)
	if err != nil {
		return nil, err
	}
	rel := filepath.ToSlash(strings.Trim(strings.TrimSpace(targetRel), "/"))
	if rel == "" {
		rel = "target"
	}
	if strings.HasPrefix(rel, "..") || strings.Contains(rel, "/../") || filepath.IsAbs(rel) {
		return nil, fmt.Errorf("rust target path %q must be relative inside workspace", targetRel)
	}
	targetAbs := filepath.Join(wsAbs, filepath.FromSlash(rel))
	info, err := os.Lstat(targetAbs)
	if err != nil || !info.IsDir() {
		return nil, fmt.Errorf("Cargo target directory %s not found", targetAbs)
	}
	return []string{rel}, nil
}
