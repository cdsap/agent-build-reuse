package gitid

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// NormalizeGitMtimes sets the modification time (mtime) of every Git-tracked regular file
// in workingDir to the commit timestamp that last modified it (falling back to HEAD's
// commit timestamp for shallow clones where earlier history isn't present).
//
// This ensures mtime-driven build systems (such as Xcode's llbuild and SwiftPM) do not
// treat freshly checked-out Git sources on CI as newer than restored build outputs.
func NormalizeGitMtimes(workingDir string) (int, error) {
	// 1. Enumerate all tracked files in the working tree.
	lsCmd := exec.Command("git", "-c", "core.quotePath=false", "ls-files", "-z")
	lsCmd.Dir = workingDir
	lsOut, err := lsCmd.Output()
	if err != nil {
		return 0, fmt.Errorf("git ls-files: %w", err)
	}
	remaining := map[string]bool{}
	for _, raw := range bytes.Split(lsOut, []byte{0}) {
		if len(raw) == 0 {
			continue
		}
		remaining[string(raw)] = true
	}
	if len(remaining) == 0 {
		return 0, nil
	}

	// 2. Determine HEAD commit timestamp as deterministic fallback (essential for depth=1 shallow CI clones).
	headTsCmd := exec.Command("git", "show", "-s", "--format=%ct", "HEAD")
	headTsCmd.Dir = workingDir
	headTsOut, err := headTsCmd.Output()
	if err != nil {
		return 0, fmt.Errorf("git show HEAD timestamp: %w", err)
	}
	headSec, err := strconv.ParseInt(strings.TrimSpace(string(headTsOut)), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("parse HEAD timestamp: %w", err)
	}
	headTime := time.Unix(headSec, 0).UTC()

	// 3. Single-pass git log to map each tracked file to its most recent commit timestamp.
	fileTimes := make(map[string]time.Time, len(remaining))
	logCmd := exec.Command("git", "-c", "core.quotePath=false", "log", "--format=@%ct", "--name-only", "--no-renames")
	logCmd.Dir = workingDir
	if logOut, err := logCmd.Output(); err == nil {
		var curTime time.Time
		for _, line := range strings.Split(string(logOut), "\n") {
			line = strings.TrimRight(line, "\r")
			if line == "" {
				continue
			}
			if strings.HasPrefix(line, "@") {
				if sec, pErr := strconv.ParseInt(strings.TrimPrefix(line, "@"), 10, 64); pErr == nil {
					curTime = time.Unix(sec, 0).UTC()
				}
				continue
			}
			if !curTime.IsZero() && remaining[line] {
				fileTimes[line] = curTime
				delete(remaining, line)
				if len(remaining) == 0 {
					break
				}
			}
		}
	}

	// Any remaining tracked files (e.g. untouched in a shallow clone) receive HEAD's commit timestamp.
	for f := range remaining {
		fileTimes[f] = headTime
	}

	updated := 0
	for rel, ts := range fileTimes {
		full := filepath.Join(workingDir, filepath.FromSlash(rel))
		info, err := os.Lstat(full)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if err := os.Chtimes(full, ts, ts); err == nil {
			updated++
		}
	}
	return updated, nil
}
