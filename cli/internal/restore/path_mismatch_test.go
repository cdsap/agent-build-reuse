package restore

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/projectstate"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

func initSimpleGitRepo(t *testing.T, dir string) {
	t.Helper()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	run("init", "-q")
	run("config", "user.name", "test")
	run("config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "README.md")
	run("commit", "-q", "-m", "initial")
}

func TestPathMismatchStrictFailVsDowngradeOutputsOnly(t *testing.T) {
	producerDir := filepath.Join(t.TempDir(), "agent-ws")
	consumerDir := filepath.Join(t.TempDir(), "ci-different-ws")
	if err := os.MkdirAll(producerDir, 0o755); err != nil {
		t.Fatal(err)
	}
	initSimpleGitRepo(t, producerDir)
	// Clone into a different absolute path to simulate $GITHUB_WORKSPACE != agent path
	if out, err := exec.Command("git", "clone", "-q", producerDir, consumerDir).CombinedOutput(); err != nil {
		t.Fatalf("git clone: %v\n%s", err, string(out))
	}

	// Create build output + quiesced .gradle executionHistory on producer
	outFile := filepath.Join(producerDir, "app", "build", "classes", "Main.class")
	histDir := filepath.Join(producerDir, ".gradle", "9.7.1", "executionHistory")
	if err := os.MkdirAll(filepath.Dir(outFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(histDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outFile, []byte("CAFEBABE"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(histDir, "executionHistory.bin"), []byte("fake-bin"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Quiesced .lock header (zeroed active-lock marker)
	if err := os.WriteFile(filepath.Join(histDir, "executionHistory.lock"), make([]byte, 32), 0o644); err != nil {
		t.Fatal(err)
	}

	localStore := store.NewLocalFileStore(t.TempDir())
	compat := model.CompatibilityRequirements{
		GradleVersion:    "9.7.1",
		JavaMajorVersion: "21",
		JavaVendor:       "Temurin",
		OSFamily:         "linux",
		OSArch:           "amd64",
		PluginVersions:   map[string]string{},
	}

	capRep, err := projectstate.NewArchiveProjectStateAdapter(localStore).Capture(projectstate.CaptureRequest{
		WorkspaceDir:           producerDir,
		Profile:                projectstate.ProfileIncrementalExperimental,
		Compatibility:          compat,
		AllowedLogicalPaths:    []string{"app/build", ".gradle/9.7.1/executionHistory"},
		RequireQuiescedHistory: false,
	})
	if err != nil {
		t.Fatalf("Capture: %v", err)
	}
	if len(capRep.Artifacts) != 2 {
		t.Fatalf("expected 2 artifacts, got %d", len(capRep.Artifacts))
	}
	if _, err := projectstate.PublishCapturedCheckpoint(localStore, projectstate.PublishOptions{
		WorkspaceDir:  producerDir,
		RepositoryID:  "org/repo",
		Namespace:     "default",
		Profile:       projectstate.ProfileIncrementalExperimental,
		Artifacts:     capRep.Artifacts,
		BindCommitRef: "HEAD",
	}); err != nil {
		t.Fatalf("PublishCapturedCheckpoint: %v", err)
	}

	coord := NewCiRestoreCoordinator(consumerDir, localStore, localStore, localStore)

	// 1. Strict mode (default): rejects before download due to workspace path mismatch
	strictRes := coord.RestoreForCheckedOutCommit(CiRestoreOptions{
		RepositoryID:                        "org/repo",
		Namespace:                           "default",
		CommitRef:                           "HEAD",
		Profile:                             projectstate.ProfileIncrementalExperimental,
		Compatibility:                       compat,
		AllowExperimentalHistory:            true,
		FallbackToOutputsOnlyOnPathMismatch: false,
	})
	if strictRes.Restored || strictRes.Reason != "WORKSPACE_PATH_MISMATCH_SKIPPED_BEFORE_DOWNLOAD" {
		t.Fatalf("expected strict path mismatch rejection, got %+v", strictRes)
	}

	// 2. Downgrade mode (--on-path-mismatch downgrade-outputs-only): skips .gradle history, restores portable app/build!
	downRes := coord.RestoreForCheckedOutCommit(CiRestoreOptions{
		RepositoryID:                        "org/repo",
		Namespace:                           "default",
		CommitRef:                           "HEAD",
		Profile:                             projectstate.ProfileIncrementalExperimental,
		Compatibility:                       compat,
		AllowExperimentalHistory:            true,
		FallbackToOutputsOnlyOnPathMismatch: true,
	})
	if !downRes.Restored || !downRes.DowngradedToOutputsOnly || downRes.RestoredArtifacts != 1 {
		t.Fatalf("expected downgraded portable restore of 1 artifact, got %+v", downRes)
	}
	if downRes.Reason != "RESTORED_DOWNGRADED_OUTPUTS_ONLY_PATH_MISMATCH" {
		t.Fatalf("unexpected downgrade reason: %s", downRes.Reason)
	}
	restoredBytes, err := os.ReadFile(filepath.Join(consumerDir, "app", "build", "classes", "Main.class"))
	if err != nil || string(restoredBytes) != "CAFEBABE" {
		t.Fatalf("expected app/build/classes/Main.class restored, err=%v bytes=%q", err, string(restoredBytes))
	}
	if _, err := os.Stat(filepath.Join(consumerDir, ".gradle", "9.7.1", "executionHistory", "executionHistory.bin")); !os.IsNotExist(err) {
		t.Fatalf("expected .gradle executionHistory NOT restored on path mismatch")
	}
}
