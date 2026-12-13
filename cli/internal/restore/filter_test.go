package restore

import (
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/projectstate"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

type spyBlobStore struct {
	store.BlobStore
	mu   sync.Mutex
	gets []string
}

func (s *spyBlobStore) Get(digest string) ([]byte, error) {
	s.mu.Lock()
	s.gets = append(s.gets, digest)
	s.mu.Unlock()
	return s.BlobStore.Get(digest)
}

func TestSelectiveRestorePathPrefixZeroDownloadsForFilteredModules(t *testing.T) {
	ws := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = ws
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	runGit("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(ws, "README.md"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "README.md")
	runGit("commit", "-m", "init")

	for _, mod := range []string{"core/model", "core/net", "feature/a", "feature/b"} {
		f := filepath.Join(ws, filepath.FromSlash(mod), "build", "out.txt")
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte("out-"+mod), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	localStore := store.NewLocalFileStore(t.TempDir())
	compat := model.CompatibilityRequirements{
		GradleVersion:    "9.7.1",
		JavaMajorVersion: "23",
		JavaVendor:       "Temurin",
		OSFamily:         "linux",
		OSArch:           "amd64",
	}

	capRep, err := projectstate.NewArchiveProjectStateAdapter(localStore).Capture(projectstate.CaptureRequest{
		WorkspaceDir:        ws,
		Profile:             projectstate.ProfileOutputsOnly,
		Compatibility:       compat,
		AllowedLogicalPaths: []string{"core/model/build", "core/net/build", "feature/a/build", "feature/b/build"},
	})
	if err != nil {
		t.Fatalf("Capture failed: %v", err)
	}
	if _, err := projectstate.PublishCapturedCheckpoint(localStore, projectstate.PublishOptions{
		WorkspaceDir:  ws,
		RepositoryID:  "org/mono",
		Namespace:     "default",
		Profile:       projectstate.ProfileOutputsOnly,
		Artifacts:     capRep.Artifacts,
		BindCommitRef: "HEAD",
	}); err != nil {
		t.Fatalf("Publish failed: %v", err)
	}

	// Remove all build dirs before selective restore.
	for _, mod := range []string{"core/model", "core/net", "feature/a", "feature/b"} {
		_ = os.RemoveAll(filepath.Join(ws, filepath.FromSlash(mod), "build"))
	}

	spy := &spyBlobStore{BlobStore: localStore}
	coord := NewCiRestoreCoordinator(ws, spy, localStore, localStore)
	res := coord.RestoreForCheckedOutCommit(CiRestoreOptions{
		RepositoryID:        "org/mono",
		Namespace:           "default",
		CommitRef:           "HEAD",
		Profile:             projectstate.ProfileOutputsOnly,
		Compatibility:       compat,
		IncludePathPrefixes: []string{":core:model", "feature/a"},
	})
	if !res.Restored || res.RestoredArtifacts != 2 {
		t.Fatalf("expected 2 selectively restored artifacts, got: %+v", res)
	}
	if len(spy.gets) != 2 {
		t.Fatalf("expected exactly 2 BlobStore.Get calls (zero for filtered-out modules), got %d", len(spy.gets))
	}
	if res.SkippedBeforeDownload["core/net/build"] != "FILTERED_OUT_BY_PATH_PREFIX" ||
		res.SkippedBeforeDownload["feature/b/build"] != "FILTERED_OUT_BY_PATH_PREFIX" {
		t.Fatalf("expected filtered-out reasons in SkippedBeforeDownload, got: %v", res.SkippedBeforeDownload)
	}
	if _, err := os.Stat(filepath.Join(ws, "core/model/build/out.txt")); err != nil {
		t.Fatalf("expected core/model/build restored: %v", err)
	}
	if _, err := os.Stat(filepath.Join(ws, "feature/a/build/out.txt")); err != nil {
		t.Fatalf("expected feature/a/build restored: %v", err)
	}
	if _, err := os.Stat(filepath.Join(ws, "core/net/build/out.txt")); !os.IsNotExist(err) {
		t.Fatalf("expected core/net/build NOT restored")
	}
}
