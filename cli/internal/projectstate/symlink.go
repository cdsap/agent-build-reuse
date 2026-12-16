package projectstate

import (
	"archive/zip"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

const maxSymlinkTargetBytes = 4096

func unsafeSymlink(name string) string { return "UNSAFE_SYMLINK_ESCAPE: " + name }

func validRelativeTarget(target string) bool {
	return target != "" && len(target) <= maxSymlinkTargetBytes &&
		!strings.HasPrefix(target, "/") && !strings.ContainsAny(target, "\\\x00:")
}

func underLogicalRoot(root, name string) bool {
	return name == root || strings.HasPrefix(name, root+"/")
}

// Validate the logical link graph without consulting the destination workspace.
// Resolve components before '..': cleaning first would hide escapes through aliases.
// Entries below links are forbidden, so extraction never writes through a link.
func validateSymlinks(roots []string, names []string, links map[string]string) string {
	// Apple workspaces commonly use case-insensitive filesystems. Resolve aliases
	// conservatively with folded names so differing case cannot conceal a chain.
	foldedLinks := make(map[string]string, len(links))
	for name, target := range links {
		key := strings.ToLower(name)
		if _, exists := foldedLinks[key]; exists {
			return unsafeSymlink(name)
		}
		foldedLinks[key] = strings.ToLower(target)
	}
	foldedRoots := make([]string, len(roots))
	for i, root := range roots {
		foldedRoots[i] = strings.ToLower(root)
	}
	for _, name := range names {
		for parent := path.Dir(strings.ToLower(name)); parent != "." && parent != "/"; parent = path.Dir(parent) {
			if _, ok := foldedLinks[parent]; ok {
				return unsafeSymlink(name)
			}
		}
	}
	return validateSymlinkTargets(foldedRoots, foldedLinks, func(name string) (string, error) {
		return foldedLinks[name], nil
	})
}

// lookup is either the manifest graph or the filesystem itself. The latter also
// accounts for filesystem-specific aliases such as Unicode normalization.
func validateSymlinkTargets(roots []string, links map[string]string, lookup func(string) (string, error)) string {
	for name, target := range links {
		root := ""
		for _, candidate := range roots {
			if underLogicalRoot(candidate, name) && len(candidate) > len(root) {
				root = candidate
			}
		}
		if root == "" || name == root || isProtectedSourceRoot(strings.ToLower(name)) || !validRelativeTarget(target) {
			return unsafeSymlink(name)
		}
		current := path.Dir(name)
		pending := strings.Split(target, "/")
		hops := 0
		for len(pending) > 0 {
			part := pending[0]
			pending = pending[1:]
			if part == "" || part == "." {
				continue
			}
			if part == ".." {
				current = path.Dir(current)
			} else {
				current = path.Join(current, part)
			}
			if !underLogicalRoot(root, current) || isProtectedSourceRoot(strings.ToLower(current)) {
				return unsafeSymlink(name)
			}
			next, err := lookup(current)
			if err != nil {
				return unsafeSymlink(name)
			}
			if next != "" {
				hops++
				if hops > 255 || !validRelativeTarget(next) {
					return unsafeSymlink(name)
				}
				pending = append(strings.Split(next, "/"), pending...)
				current = path.Dir(current)
			}
		}
	}
	return ""
}

func filesystemSymlinkReason(wsAbs string, roots []string, links map[string]string) string {
	return validateSymlinkTargets(roots, links, func(name string) (string, error) {
		p := filepath.Join(wsAbs, filepath.FromSlash(name))
		info, err := os.Lstat(p)
		if os.IsNotExist(err) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return os.Readlink(p)
		}
		return "", nil
	})
}

func scanCapturePaths(wsAbs, targetPath string) ([]string, map[string]string, error) {
	root, err := filepath.Rel(wsAbs, targetPath)
	if err != nil {
		return nil, nil, err
	}
	links := map[string]string{}
	var names, paths []string
	err = filepath.WalkDir(targetPath, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		rel, err := filepath.Rel(wsAbs, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		paths = append(paths, p)
		if d.Type()&os.ModeSymlink != 0 {
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			names = append(names, rel)
			links[rel] = target
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	if reason := validateSymlinks([]string{filepath.ToSlash(root)}, names, links); reason != "" {
		return nil, nil, fmt.Errorf("%s", reason)
	}
	if reason := filesystemSymlinkReason(wsAbs, []string{filepath.ToSlash(root)}, links); reason != "" {
		return nil, nil, fmt.Errorf("%s", reason)
	}
	return paths, links, nil
}

// Read and validate all ZIP links before any payload is extracted. Target sizes
// are bounded independently of the archive's total decompression budget.
func zipSymlinks(files []*zip.File, roots []string, maxBytes int64) (map[string]string, string) {
	links := map[string]string{}
	var names []string
	seen := map[string]bool{}
	var targetBytes int64
	for _, f := range files {
		name := strings.TrimSuffix(f.Name, "/")
		names = append(names, name)
		if seen[name] {
			return nil, unsafeSymlink(name)
		}
		seen[name] = true
		if f.Mode()&os.ModeSymlink == 0 {
			continue
		}
		if strings.HasSuffix(f.Name, "/") {
			return nil, unsafeSymlink(name)
		}
		r, err := f.Open()
		if err != nil {
			return nil, "ARCHIVE_CORRUPT: " + err.Error()
		}
		data, err := io.ReadAll(io.LimitReader(r, maxSymlinkTargetBytes+1))
		_ = r.Close()
		if err != nil {
			return nil, "ARCHIVE_CORRUPT: " + err.Error()
		}
		targetBytes += int64(len(data))
		if targetBytes > maxBytes {
			return nil, "SIZE_BOMB_LIMIT_EXCEEDED"
		}
		links[name] = string(data)
	}
	return links, validateSymlinks(roots, names, links)
}

func installSymlinks(stagingRoot string, roots []string, links map[string]string) string {
	for name, target := range links {
		if reason := symlinkParentReason(stagingRoot, name); reason != "" {
			return reason
		}
		dest := filepath.Join(stagingRoot, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return "MKDIR_FAILED: " + err.Error()
		}
		if err := os.Symlink(target, dest); err != nil {
			return "SYMLINK_FAILED: " + err.Error()
		}
	}
	return filesystemSymlinkReason(stagingRoot, roots, links)
}

// The owned root is replaced wholesale, but its parents are retained. Never
// traverse a pre-existing workspace alias when capturing or installing a root.
func symlinkParentReason(wsAbs, logicalRoot string) string {
	current := wsAbs
	parts := strings.Split(logicalRoot, "/")
	for _, part := range parts[:len(parts)-1] {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) {
			return ""
		}
		if err != nil {
			return "PARENT_STAT_ERROR: " + err.Error()
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return unsafeSymlink(logicalRoot)
		}
	}
	return ""
}
