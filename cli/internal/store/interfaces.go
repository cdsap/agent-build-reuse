package store

import (
	"io"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

// BlobStore stores content-addressed immutable blobs keyed by sha256:<hex>.
type BlobStore interface {
	Put(data []byte) (model.BlobRef, error)
	Get(digest string) ([]byte, error)
	Exists(digest string) (bool, error)
}

// StreamingBlobStore extends BlobStore with streaming I/O for large payloads.
type StreamingBlobStore interface {
	BlobStore
	PutStream(r io.Reader, expectedDigest string, sizeBytes int64) (model.BlobRef, error)
	GetStream(digest string) (io.ReadCloser, error)
}

// BatchBlobPresenceStore extends BlobStore with single-round-trip missing-digest queries.
type BatchBlobPresenceStore interface {
	BlobStore
	FindMissing(digests []string) (map[string]bool, error)
}

// BatchBlobTransferStore extends BlobStore with compressed multi-blob upload and download.
type BatchBlobTransferStore interface {
	BlobStore
	PutBatch(blobs map[string][]byte) error
	GetBatch(digests []string) (map[string][]byte, error)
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
