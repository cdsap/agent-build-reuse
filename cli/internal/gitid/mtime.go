package gitid

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/pool"
)

const normalizeMtimeWorkers = 16

// NormalizeGitMtimes sets the modification time (mtime) of every Git-tracked regular file
// in workingDir to the commit timestamp that last modified it (falling back to HEAD's
// commit timestamp for shallow clones where earlier history isn't present).
//
// It streams `git log` and stops as soon as every tracked file has been assigned a commit
// timestamp, then applies os.Chtimes concurrently (skipping files already at the target mtime).
//
// This ensures mtime-driven build systems (such as Xcode's llbuild, SwiftPM, Cargo, and Ninja)
// do not treat freshly checked-out Git sources on CI as newer than restored build outputs.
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

	// 3. Stream single-pass git log and stop early once every tracked file has its latest commit timestamp.
	fileTimes := make(map[string]time.Time, len(remaining))
	logCmd := exec.Command("git", "-c", "core.quotePath=false", "log", "--format=@%ct", "--name-only", "--no-renames")
	logCmd.Dir = workingDir
	if stdout, pipeErr := logCmd.StdoutPipe(); pipeErr == nil {
		if startErr := logCmd.Start(); startErr == nil {
			scanner := bufio.NewScanner(stdout)
			scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
			var curTime time.Time
			for scanner.Scan() {
				line := strings.TrimRight(scanner.Text(), "\r")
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
			_ = stdout.Close()
			if len(remaining) == 0 && logCmd.Process != nil {
				_ = logCmd.Process.Kill()
			}
			_ = logCmd.Wait()
		}
	}

	// Any remaining tracked files (e.g. untouched in a shallow clone) receive HEAD's commit timestamp.
	for f := range remaining {
		fileTimes[f] = headTime
	}

	type mtimeTask struct {
		rel string
		ts  time.Time
	}
	tasks := make([]mtimeTask, 0, len(fileTimes))
	for rel, ts := range fileTimes {
		tasks = append(tasks, mtimeTask{rel: rel, ts: ts})
	}

	var updated atomic.Int64
	_ = pool.ForEachIndex(context.Background(), normalizeMtimeWorkers, len(tasks), func(_ context.Context, idx int) error {
		t := tasks[idx]
		full := filepath.Join(workingDir, filepath.FromSlash(t.rel))
		info, err := os.Lstat(full)
		if err != nil || !info.Mode().IsRegular() {
			return nil
		}
		if info.ModTime().UTC().Equal(t.ts) {
			updated.Add(1)
			return nil
		}
		if err := os.Chtimes(full, t.ts, t.ts); err == nil {
			updated.Add(1)
		}
		return nil
	})
	return int(updated.Load()), nil
}
