package store

import "github.com/cdsap/agent-build-reuse/cli/internal/model"

// BlobStore stores content-addressed immutable blobs keyed by sha256:<hex>.
type BlobStore interface {
	Put(data []byte) (model.BlobRef, error)
	Get(digest string) ([]byte, error)
	Exists(digest string) (bool, error)
}

// BatchBlobPresenceStore extends BlobStore with single-round-trip missing-digest queries.
type BatchBlobPresenceStore interface {
	BlobStore
	FindMissing(digests []string) (map[string]bool, error)
}

// ManifestStore publishes immutable checkpoints and manages atomic commit bindings.
type ManifestStore interface {
	PublishCheckpoint(cp model.Checkpoint) (string, error)
	ReadCheckpoint(repositoryID, namespace, checkpointID string) (*model.Checkpoint, error)
	CheckpointDigest(repositoryID, namespace, checkpointID string) (string, error)
	BindCommit(binding model.CommitBinding, expectedPreviousRevision *int64) (model.CommitBinding, error)
}

// CheckpointLookup resolves published checkpoints by commit SHA or Git tree SHA.
type CheckpointLookup interface {
	FindByCommit(repositoryID, namespace, commitSHA string) (*model.CommitBinding, error)
	FindByTree(repositoryID, namespace, treeSHA string) (*model.CommitBinding, error)
}
