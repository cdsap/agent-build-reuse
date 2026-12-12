package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

// LocalFileStore mirrors Kotlin core's LocalFileStore directory layout byte-for-byte.
type LocalFileStore struct {
	RootDir string
	mu      sync.Mutex
}

func NewLocalFileStore(rootDir string) *LocalFileStore {
	return &LocalFileStore{RootDir: rootDir}
}

func (s *LocalFileStore) BlobPath(digest string) (string, error) {
	hexPart, err := model.SHA256Hex(digest)
	if err != nil {
		return "", err
	}
	return filepath.Join(s.RootDir, "blobs", "sha256", hexPart[:2], hexPart), nil
}

func (s *LocalFileStore) Put(data []byte) (model.BlobRef, error) {
	digest := model.SHA256Bytes(data)
	target, err := s.BlobPath(digest)
	if err != nil {
		return model.BlobRef{}, err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return model.BlobRef{}, err
	}
	if _, err := os.Stat(target); err == nil {
		existingDigest, _, err := model.SHA256File(target)
		if err != nil {
			return model.BlobRef{}, err
		}
		if existingDigest != digest {
			return model.BlobRef{}, fmt.Errorf("%w: existing blob at %s has digest %s (expected %s)", model.ErrCorruptedBlob, target, existingDigest, digest)
		}
		return model.BlobRef{Digest: digest, SizeBytes: int64(len(data))}, nil
	}
	if err := writeImmutable(target, data, "blob "+digest); err != nil {
		return model.BlobRef{}, err
	}
	return model.BlobRef{Digest: digest, SizeBytes: int64(len(data))}, nil
}

func (s *LocalFileStore) Get(digest string) ([]byte, error) {
	target, err := s.BlobPath(digest)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(target)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	actual := model.SHA256Bytes(data)
	if actual != digest {
		return nil, fmt.Errorf("%w: blob %s failed integrity check (actual %s)", model.ErrCorruptedBlob, digest, actual)
	}
	return data, nil
}

func (s *LocalFileStore) Exists(digest string) (bool, error) {
	target, err := s.BlobPath(digest)
	if err != nil {
		return false, err
	}
	_, err = os.Stat(target)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func (s *LocalFileStore) checkpointPath(repositoryID, namespace, checkpointID string) (string, error) {
	repoKey, err := model.RepoKey(repositoryID)
	if err != nil {
		return "", err
	}
	if err := model.RequireValidNamespace(namespace); err != nil {
		return "", err
	}
	if err := model.RequireValidID("checkpointId", checkpointID); err != nil {
		return "", err
	}
	return filepath.Join(s.RootDir, "manifests", fmt.Sprintf("v%d", model.SchemaVersionV1), repoKey, namespace, "checkpoints", checkpointID+".json"), nil
}

func (s *LocalFileStore) commitBindingPath(repositoryID, namespace, commitSHA string) (string, error) {
	repoKey, err := model.RepoKey(repositoryID)
	if err != nil {
		return "", err
	}
	if err := model.RequireValidNamespace(namespace); err != nil {
		return "", err
	}
	if err := model.RequireValidGitObjectID("commitSha", commitSHA); err != nil {
		return "", err
	}
	return filepath.Join(s.RootDir, "bindings", fmt.Sprintf("v%d", model.SchemaVersionV1), repoKey, namespace, "commits", commitSHA+".json"), nil
}

func (s *LocalFileStore) treeBindingPath(repositoryID, namespace, treeSHA string) (string, error) {
	repoKey, err := model.RepoKey(repositoryID)
	if err != nil {
		return "", err
	}
	if err := model.RequireValidNamespace(namespace); err != nil {
		return "", err
	}
	if err := model.RequireValidGitObjectID("treeSha", treeSHA); err != nil {
		return "", err
	}
	return filepath.Join(s.RootDir, "bindings", fmt.Sprintf("v%d", model.SchemaVersionV1), repoKey, namespace, "trees", treeSHA+".json"), nil
}

func (s *LocalFileStore) PublishCheckpoint(cp model.Checkpoint) (string, error) {
	if cp.SchemaVersion == 0 {
		cp.SchemaVersion = model.SchemaVersionV1
	}
	if cp.SchemaVersion != model.SchemaVersionV1 {
		return "", fmt.Errorf("%w: %d", model.ErrUnsupportedVer, cp.SchemaVersion)
	}
	if cp.SelectedInvocationIDs == nil {
		cp.SelectedInvocationIDs = []string{}
	}
	if cp.RequestedTaskCoverage == nil {
		cp.RequestedTaskCoverage = []string{}
	}
	if cp.CacheEntries == nil {
		cp.CacheEntries = []model.CacheEntry{}
	}
	if cp.StateArtifacts == nil {
		cp.StateArtifacts = []model.StateArtifact{}
	}
	if cp.SourceState.ExternalInputKeys == nil {
		cp.SourceState.ExternalInputKeys = []string{}
	}
	target, err := s.checkpointPath(cp.RepositoryID, cp.Namespace, cp.CheckpointID)
	if err != nil {
		return "", err
	}
	canonical, err := model.CanonicalMarshal(cp)
	if err != nil {
		return "", err
	}
	digest := model.SHA256Bytes(canonical)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return "", err
	}
	if err := writeImmutable(target, canonical, "checkpoint "+cp.CheckpointID); err != nil {
		return "", err
	}
	return digest, nil
}

func (s *LocalFileStore) ReadCheckpoint(repositoryID, namespace, checkpointID string) (*model.Checkpoint, error) {
	target, err := s.checkpointPath(repositoryID, namespace, checkpointID)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(target)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	cp, err := model.DecodeVersioned[model.Checkpoint](data, model.SchemaVersionV1)
	if err != nil {
		return nil, err
	}
	return &cp, nil
}

func (s *LocalFileStore) CheckpointDigest(repositoryID, namespace, checkpointID string) (string, error) {
	cp, err := s.ReadCheckpoint(repositoryID, namespace, checkpointID)
	if err != nil || cp == nil {
		return "", err
	}
	return model.ManifestDigest(*cp)
}

func (s *LocalFileStore) BindCommit(binding model.CommitBinding, expectedPreviousRevision *int64) (model.CommitBinding, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if binding.SchemaVersion == 0 {
		binding.SchemaVersion = model.SchemaVersionV1
	}
	commitPath, err := s.commitBindingPath(binding.RepositoryID, binding.Namespace, binding.CommitSHA)
	if err != nil {
		return model.CommitBinding{}, err
	}
	treePath, err := s.treeBindingPath(binding.RepositoryID, binding.Namespace, binding.TreeSHA)
	if err != nil {
		return model.CommitBinding{}, err
	}

	if existingBytes, err := os.ReadFile(commitPath); err == nil {
		existing, decErr := model.DecodeVersioned[model.CommitBinding](existingBytes, model.SchemaVersionV1)
		if decErr == nil {
			if existing.CheckpointID == binding.CheckpointID && existing.CheckpointDigest == binding.CheckpointDigest && existing.TreeSHA == binding.TreeSHA {
				return existing, nil
			}
			if expectedPreviousRevision == nil || *expectedPreviousRevision != existing.Revision {
				return model.CommitBinding{}, fmt.Errorf("%w: commit %s already bound at revision %d", model.ErrConflict, binding.CommitSHA, existing.Revision)
			}
			binding.Revision = existing.Revision + 1
		}
	}

	payload, err := model.CanonicalMarshal(binding)
	if err != nil {
		return model.CommitBinding{}, err
	}
	if err := writeAtomicReplace(commitPath, payload); err != nil {
		return model.CommitBinding{}, err
	}
	if err := writeAtomicReplace(treePath, payload); err != nil {
		return model.CommitBinding{}, err
	}
	return binding, nil
}

func (s *LocalFileStore) FindByCommit(repositoryID, namespace, commitSHA string) (*model.CommitBinding, error) {
	p, err := s.commitBindingPath(repositoryID, namespace, commitSHA)
	if err != nil {
		return nil, err
	}
	return readBindingFile(p)
}

func (s *LocalFileStore) FindByTree(repositoryID, namespace, treeSHA string) (*model.CommitBinding, error) {
	p, err := s.treeBindingPath(repositoryID, namespace, treeSHA)
	if err != nil {
		return nil, err
	}
	return readBindingFile(p)
}

func readBindingFile(path string) (*model.CommitBinding, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	b, err := model.DecodeVersioned[model.CommitBinding](data, model.SchemaVersionV1)
	if err != nil {
		return nil, err
	}
	return &b, nil
}
