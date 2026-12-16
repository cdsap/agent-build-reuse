package projectstate

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// DiscoverGoPaths captures a workspace-local GOCACHE. Global caches must be
// relocated before building; they cannot be safely installed by project-state.
func DiscoverGoPaths(wsDir, cacheDir string) ([]string, error) {
	if cacheDir == "" {
		cacheDir = os.Getenv("GOCACHE")
	}
	if cacheDir == "" {
		cacheDir = ".gocache"
	}
	ws, err := filepath.Abs(wsDir)
	if err != nil {
		return nil, err
	}
	target := cacheDir
	if !filepath.IsAbs(target) {
		target = filepath.Join(ws, target)
	}
	rel, err := filepath.Rel(ws, target)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, fmt.Errorf("GOCACHE must be inside workspace; set GOCACHE to an absolute workspace-local directory before building")
	}
	cur := ws
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("Go cache %q must be a directory without symlink components", cacheDir)
		}
	}
	logical := filepath.ToSlash(rel)
	if isForbiddenRoot(logical, ProfileOutputsOnly) {
		return nil, fmt.Errorf("unsafe Go cache path %q", logical)
	}
	return []string{logical}, nil
}

// DiscoverNodePaths finds reusable outputs in root and workspace packages,
// without traversing dependencies, VCS metadata, or generated output trees.
func DiscoverNodePaths(wsDir string) ([]string, error) {
	var paths []string
	err := filepath.WalkDir(wsDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if p == wsDir {
			return nil
		}
		rel, err := filepath.Rel(wsDir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", ".agent-build-reuse", ".gradle", ".gocache", "build", "coverage":
				return filepath.SkipDir
			case "dist", ".turbo":
				if !isForbiddenRoot(rel, ProfileOutputsOnly) {
					paths = append(paths, rel)
				}
				return filepath.SkipDir
			case ".next":
				cache := filepath.Join(p, "cache")
				if info, err := os.Lstat(cache); err == nil && info.IsDir() && !isForbiddenRoot(rel+"/cache", ProfileOutputsOnly) {
					paths = append(paths, rel+"/cache")
				} else if err != nil && !os.IsNotExist(err) {
					return err
				}
				return filepath.SkipDir
			}
		} else if (strings.HasSuffix(d.Name(), ".tsbuildinfo") || d.Name() == "tsbuildinfo") && d.Type().IsRegular() && !isForbiddenRoot(rel, ProfileOutputsOnly) {
			paths = append(paths, rel)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(paths)
	return paths, nil
}
