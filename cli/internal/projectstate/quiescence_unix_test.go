//go:build unix

package projectstate

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

func TestQuiescenceHeldUnixLock(t *testing.T) {
	ws := t.TempDir()
	histDir := filepath.Join(ws, ".gradle/9.7.1/executionHistory")
	if err := os.MkdirAll(histDir, 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := NewArchiveProjectStateAdapter(store.NewLocalFileStore(t.TempDir()))
	// Active OS lock -> rejected with DAEMON_NOT_QUIESCED
	lockPath := filepath.Join(histDir, "executionHistory.lock")
	_ = os.WriteFile(lockPath, bytes.Repeat([]byte{1}, 17), 0o644)
	lf, err := os.OpenFile(lockPath, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
		repLocked, _ := adapter.Capture(CaptureRequest{
			WorkspaceDir:           ws,
			Profile:                ProfileIncrementalExperimental,
			Compatibility:          baseCompat(),
			AllowedLogicalPaths:    []string{".gradle/9.7.1/executionHistory"},
			RequireQuiescedHistory: true,
		})
		_ = syscall.Flock(int(lf.Fd()), syscall.LOCK_UN)
		if len(repLocked.Artifacts) != 0 || !strings.HasPrefix(repLocked.SkippedPaths[".gradle/9.7.1/executionHistory"], "DAEMON_NOT_QUIESCED") {
			t.Fatalf("expected DAEMON_NOT_QUIESCED, got %v", repLocked.SkippedPaths)
		}
	}
	_ = lf.Close()
}
