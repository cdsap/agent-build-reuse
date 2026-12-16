package projectstate

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
)

// crossDeviceFallbackCount tracks how many times moveCrossDeviceSafe fell back
// from O(1) os.Rename to recursive copy (used by tests to verify same-FS staging).
var crossDeviceFallbackCount atomic.Int64

func isSubPath(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	return rel == "." || (!strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel))
}

// workspaceTempDir creates a temporary directory inside <wsAbs>/.agent-build-reuse/.tmp
// so transactional staging and backup live on the same filesystem as the workspace
// (making os.Rename an O(1) atomic directory move instead of an EXDEV recursive copy).
func workspaceTempDir(wsAbs, prefix string) (string, func(), error) {
	tmpRoot := filepath.Join(wsAbs, ".agent-build-reuse", ".tmp")
	if err := os.MkdirAll(tmpRoot, 0o755); err == nil {
		dir, err := os.MkdirTemp(tmpRoot, prefix)
		if err == nil {
			cleanup := func() {
				_ = os.RemoveAll(dir)
				_ = os.Remove(tmpRoot) // succeeds only when empty
			}
			return dir, cleanup, nil
		}
	}
	dir, err := os.MkdirTemp("", prefix)
	if err != nil {
		return "", func() {}, err
	}
	return dir, func() { _ = os.RemoveAll(dir) }, nil
}

// hasOverlappingRoots reports whether any two logical paths share an ancestor/descendant
// relationship (or are equal), in which case installs must be serialized to avoid races.
func hasOverlappingRoots(paths []string) bool {
	for i := 0; i < len(paths); i++ {
		a := paths[i]
		for j := i + 1; j < len(paths); j++ {
			b := paths[j]
			if a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/") {
				return true
			}
		}
	}
	return false
}

func moveCrossDeviceSafe(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	crossDeviceFallbackCount.Add(1)
	// Fallback for cross-filesystem tmp -> workspace moves (e.g., /tmp tmpfs -> workspace ext4 in Linux containers)
	if err := copyRecursive(src, dst); err != nil {
		return err
	}
	return os.RemoveAll(src)
}

func copyRecursive(src, dst string) error {
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(src)
		if err != nil {
			return err
		}
		return os.Symlink(target, dst)
	}
	if info.IsDir() {
		if err := os.MkdirAll(dst, info.Mode().Perm()); err != nil {
			return err
		}
		entries, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if err := copyRecursive(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
				return err
			}
		}
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}
