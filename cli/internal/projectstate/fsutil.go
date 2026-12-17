package projectstate

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

// crossDeviceFallbackCount tracks how many times moveCrossDeviceSafe fell back
// from O(1) os.Rename to recursive copy (used by tests to verify same-FS staging).
var crossDeviceFallbackCount atomic.Int64

func isSubPath(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel))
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
		a := filesystemPathKey(paths[i])
		for j := i + 1; j < len(paths); j++ {
			b := filesystemPathKey(paths[j])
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

// Logical paths are portable slash paths. Windows additionally aliases device
// names, trailing dots/spaces and NTFS alternate data streams.
func requireValidLogicalPath(raw string) (string, error) {
	lp, err := model.RequireValidLogicalPath(raw)
	if err != nil {
		return "", err
	}
	if runtime.GOOS == "windows" {
		if !filepath.IsLocal(filepath.FromSlash(lp)) {
			return "", fmt.Errorf("%w: non-local Windows path %q", model.ErrInvalidID, raw)
		}
		for _, seg := range strings.Split(lp, "/") {
			if isUnsafeWindowsSegment(seg) {
				return "", fmt.Errorf("%w: unsafe Windows path %q", model.ErrInvalidID, raw)
			}
		}
	}
	return lp, nil
}

func isUnsafeWindowsSegment(seg string) bool {
	if strings.ContainsAny(seg, `<>:"|?*`) || strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, " ") {
		return true
	}
	for i := 0; i < len(seg); i++ {
		if seg[i] < 0x20 {
			return true
		}
	}
	base := seg
	if dot := strings.IndexByte(base, '.'); dot >= 0 {
		base = base[:dot]
	}
	base = strings.TrimRight(base, " ")
	switch strings.ToUpper(base) {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return true
	}
	return false
}

func filesystemPathKey(p string) string {
	if runtime.GOOS == "windows" {
		return strings.ToLower(p)
	}
	return p
}

// Check existing parents without following symlinks or Windows junctions. The
// workspace itself may be reached through a symlink (for example /var on macOS).
func hasSymlinkParent(workspace, target string) bool {
	for parent := filepath.Dir(target); parent != workspace; parent = filepath.Dir(parent) {
		if !isSubPath(workspace, parent) {
			return true
		}
		info, err := os.Lstat(parent)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return true
		}
	}
	return false
}
