package projectstate

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

const MinGradleLockHeaderBytes = 17

type QuiescenceResult struct {
	Status       string
	CheckedLocks int
	Detail       string
}

func (q QuiescenceResult) IsQuiesced() bool { return q.Status == "QUIESCED" }

// ValidateHistoryRoot ensures Gradle PersistentCache locks are cleanly quiesced (ABR-14).
func ValidateHistoryRoot(historyRoot string) QuiescenceResult {
	if _, err := os.Lstat(historyRoot); err != nil {
		return QuiescenceResult{Status: "INVALID_HISTORY_LOCK", Detail: "History root does not exist: " + historyRoot}
	}
	var lockFiles []string
	hasBin := false
	_ = filepath.WalkDir(historyRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		name := d.Name()
		if strings.HasSuffix(name, ".lock") {
			lockFiles = append(lockFiles, p)
		} else if strings.HasSuffix(name, ".bin") && name != "last-build.bin" {
			hasBin = true
		}
		return nil
	})
	if hasBin && len(lockFiles) == 0 {
		return QuiescenceResult{
			Status: "INVALID_HISTORY_LOCK",
			Detail: "PersistentCache .bin files exist without required .lock headers",
		}
	}
	sort.Strings(lockFiles)
	for _, lf := range lockFiles {
		info, err := os.Stat(lf)
		if err != nil || info.Size() < MinGradleLockHeaderBytes {
			sz := int64(0)
			if info != nil {
				sz = info.Size()
			}
			return QuiescenceResult{
				Status:       "INVALID_HISTORY_LOCK",
				CheckedLocks: len(lockFiles),
				Detail:       fmt.Sprintf("Lock header too small (%dB < %dB): %s", sz, MinGradleLockHeaderBytes, filepath.Base(lf)),
			}
		}
		if !probeExclusiveOSLock(lf) {
			return QuiescenceResult{
				Status:       "DAEMON_NOT_QUIESCED",
				CheckedLocks: len(lockFiles),
				Detail:       "Active OS lock held on " + filepath.Base(lf) + "; stop Gradle daemon (--stop) before capture",
			}
		}
	}
	return QuiescenceResult{
		Status:       "QUIESCED",
		CheckedLocks: len(lockFiles),
		Detail:       fmt.Sprintf("All %d lock header(s) verified quiesced", len(lockFiles)),
	}
}

func QuiesceGradleDaemons(workspaceDir string) bool {
	wrapperName := "gradlew"
	if runtime.GOOS == "windows" {
		wrapperName = "gradlew.bat"
	}
	wrapper := filepath.Join(workspaceDir, wrapperName)
	if _, err := os.Stat(wrapper); err != nil {
		return false
	}
	cmd := exec.Command(wrapper, "--stop")
	if runtime.GOOS == "windows" {
		cmd = exec.Command("cmd.exe", "/c", `.\gradlew.bat`, "--stop")
	}
	cmd.Dir = workspaceDir
	return cmd.Run() == nil
}
