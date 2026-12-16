package gc

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/projectstate"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

func TestCollectReachabilityAndDryRun(t *testing.T) {
	root := t.TempDir()
	local := store.NewLocalFileStore(root)
	objects := store.NewLocalObjectStore(root)
	put := func(data []byte) model.BlobRef {
		ref, err := local.Put(data)
		if err != nil {
			t.Fatal(err)
		}
		return ref
	}
	shared := put([]byte("shared"))
	orphan := put([]byte("orphan"))
	child := put([]byte("child"))
	manifest, _ := model.CanonicalMarshal(projectstate.CASFileManifest{SchemaVersion: 1, Files: []projectstate.CASFileEntry{{BlobDigest: child.Digest}}})
	cas := put(manifest)
	for _, cp := range []model.Checkpoint{
		{SchemaVersion: 1, RepositoryID: "repo-a", Namespace: "default", CheckpointID: "old", CreatedAt: "2020-01-01T00:00:00Z", CacheEntries: []model.CacheEntry{{PayloadDigest: shared.Digest}}},
		{SchemaVersion: 1, RepositoryID: "repo-b", Namespace: "default", CheckpointID: "new", CreatedAt: time.Now().UTC().Format(time.RFC3339), CacheEntries: []model.CacheEntry{{PayloadDigest: shared.Digest}}, StateArtifacts: []model.StateArtifact{{Kind: projectstate.KindCASFileManifest, BlobDigest: cas.Digest}}},
	} {
		if _, err := local.PublishCheckpoint(cp); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-30 * 24 * time.Hour)
	if err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			return os.Chtimes(p, old, old)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	report, err := Collect(objects, time.Now().Add(-7*24*time.Hour), true)
	if err != nil || len(report.Candidates) != 2 {
		t.Fatalf("%+v %v", report, err)
	}
	if ok, _ := local.Exists(orphan.Digest); !ok {
		t.Fatal("dry-run deleted blob")
	}
	report, err = Collect(objects, time.Now().Add(-7*24*time.Hour), false)
	if err != nil || len(report.Deleted) != 2 {
		t.Fatalf("%+v %v", report, err)
	}
	for _, ref := range []model.BlobRef{shared, child, cas} {
		if ok, _ := local.Exists(ref.Digest); !ok {
			t.Fatalf("deleted reachable %s", ref.Digest)
		}
	}
	if ok, _ := local.Exists(orphan.Digest); ok {
		t.Fatal("orphan retained")
	}
}

func TestMalformedMetadataAbortsBeforeDeletion(t *testing.T) {
	s := store.NewLocalObjectStore(t.TempDir())
	if err := s.PutObject("manifests/v1/repo/default/checkpoints/bad.json", []byte("{"), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := Collect(s, time.Now(), false); err == nil {
		t.Fatal("accepted malformed metadata")
	}
	if ok, _ := s.ExistsObject("manifests/v1/repo/default/checkpoints/bad.json"); !ok {
		t.Fatal("deleted before validation")
	}
}

func TestBindingsSignaturesAndRecentBlobs(t *testing.T) {
	root := t.TempDir()
	local := store.NewLocalFileStore(root)
	objects := store.NewLocalObjectStore(root)
	ref, err := local.Put([]byte("recent orphan"))
	if err != nil {
		t.Fatal(err)
	}
	cp := model.Checkpoint{SchemaVersion: 1, RepositoryID: "repo", Namespace: "default", CheckpointID: "expired", CreatedAt: "2020-01-01T00:00:00Z"}
	digest, err := local.PublishCheckpoint(cp)
	if err != nil {
		t.Fatal(err)
	}
	binding := model.CommitBinding{SchemaVersion: 1, RepositoryID: "repo", Namespace: "default", CheckpointID: "expired", CheckpointDigest: digest, CommitSHA: strings.Repeat("a", 40), TreeSHA: strings.Repeat("b", 40)}
	if _, err := local.BindCommit(binding, nil); err != nil {
		t.Fatal(err)
	}
	rk, _ := model.RepoKey("repo")
	cpKey := "manifests/v1/" + rk + "/default/checkpoints/expired.json"
	sigKey := strings.TrimSuffix(cpKey, ".json") + ".sig"
	if err := objects.PutObject(sigKey, []byte("signature"), ""); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-30 * 24 * time.Hour)
	if err := os.Chtimes(filepath.Join(root, cpKey), old, old); err != nil {
		t.Fatal(err)
	}
	report, err := Collect(objects, time.Now().Add(-7*24*time.Hour), false)
	if err != nil || len(report.Deleted) != 4 {
		t.Fatalf("%+v %v", report, err)
	}
	if ok, _ := local.Exists(ref.Digest); !ok {
		t.Fatal("deleted recent orphan")
	}
	if b, err := local.FindByCommit("repo", "default", binding.CommitSHA); err != nil || b != nil {
		t.Fatalf("stale binding: %+v %v", b, err)
	}
}

type failingStore struct {
	store.ObjectStore
	listError   bool
	deleteError bool
}

func (s failingStore) ListPrefix(prefix string) ([]store.ObjectInfo, error) {
	if s.listError {
		return nil, fmt.Errorf("listing failed")
	}
	return s.ObjectStore.ListPrefix(prefix)
}
func (s failingStore) DeleteObject(key string) error {
	if s.deleteError {
		return fmt.Errorf("deletion failed")
	}
	return s.ObjectStore.DeleteObject(key)
}

func TestStorageFailuresAndCASCorruption(t *testing.T) {
	root := t.TempDir()
	objects := store.NewLocalObjectStore(root)
	local := store.NewLocalFileStore(root)
	ref, err := local.Put([]byte("orphan"))
	if err != nil {
		t.Fatal(err)
	}
	p, _ := local.BlobPath(ref.Digest)
	old := time.Now().Add(-30 * 24 * time.Hour)
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatal(err)
	}
	for _, s := range []failingStore{{ObjectStore: objects, listError: true}, {ObjectStore: objects, deleteError: true}} {
		report, err := Collect(s, time.Now(), false)
		if err == nil || len(report.Deleted) != 0 {
			t.Fatalf("%+v %v", report, err)
		}
		if ok, _ := local.Exists(ref.Digest); !ok {
			t.Fatal("deleted after storage failure")
		}
	}
	cas, err := local.Put([]byte(`{"schemaVersion":1,"files":[{"blobDigest":"invalid"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	_, err = local.PublishCheckpoint(model.Checkpoint{SchemaVersion: 1, RepositoryID: "repo", Namespace: "default", CheckpointID: "keep", CreatedAt: time.Now().Format(time.RFC3339Nano), StateArtifacts: []model.StateArtifact{{Kind: projectstate.KindCASFileManifest, BlobDigest: cas.Digest}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Collect(objects, time.Now().Add(-7*24*time.Hour), false); err == nil {
		t.Fatal("accepted invalid CAS reference")
	}
	if ok, _ := local.Exists(ref.Digest); !ok {
		t.Fatal("deleted before CAS validation")
	}
}

func TestMalformedReferenceMetadata(t *testing.T) {
	for _, kind := range []string{"cas-without-files", "invalid-binding"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			objects := store.NewLocalObjectStore(root)
			local := store.NewLocalFileStore(root)
			if kind == "cas-without-files" {
				ref, err := local.Put([]byte(`{"schemaVersion":1}`))
				if err != nil {
					t.Fatal(err)
				}
				_, err = local.PublishCheckpoint(model.Checkpoint{SchemaVersion: 1, RepositoryID: "repo", Namespace: "default", CheckpointID: "keep", CreatedAt: time.Now().Format(time.RFC3339Nano), StateArtifacts: []model.StateArtifact{{Kind: projectstate.KindCASFileManifest, BlobDigest: ref.Digest}}})
				if err != nil {
					t.Fatal(err)
				}
			} else {
				rk, _ := model.RepoKey("repo")
				payload, err := model.CanonicalMarshal(model.CommitBinding{SchemaVersion: 1, RepositoryID: "repo", Namespace: "default", CheckpointID: "keep"})
				if err != nil {
					t.Fatal(err)
				}
				if err := objects.PutObject("bindings/v1/"+rk+"/default/commits/bad.json", payload, ""); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := Collect(objects, time.Now().Add(-24*time.Hour), false); err == nil {
				t.Fatal("accepted malformed reference metadata")
			}
		})
	}
}
