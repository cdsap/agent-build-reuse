package projectstate

import (
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

const (
	KindCASFileManifest       = "CAS_FILE_MANIFEST"
	KindIncrementalHistoryCAS = "INCREMENTAL_HISTORY_CAS_MANIFEST"
	DefaultCASConcurrency     = 32
	DefaultMaxCASCacheBytes   = 64 * 1024 * 1024 // 64 MiB in-memory cap before spilling to workspace tmp
	casBatchUploadMaxBlobs    = 256
	casBatchUploadMaxBytes    = 4 * 1024 * 1024 // 4 MiB uncompressed per batch PUT
	casBatchDownloadMaxBlobs  = 256
	casBatchWorkerConcurrency = 8
)

// CASFileEntry describes one regular file stored by SHA-256 content digest.
type CASFileEntry struct {
	Path            string `json:"path"`
	BlobDigest      string `json:"blobDigest,omitempty"`
	SizeBytes       int64  `json:"sizeBytes"`
	Executable      bool   `json:"executable,omitempty"`
	ModTimeUnixNano int64  `json:"modTimeUnixNano,omitempty"`
	SymlinkTarget   string `json:"symlinkTarget,omitempty"`
}

// CASFileManifest is the versioned directory manifest persisted as a CAS blob.
type CASFileManifest struct {
	SchemaVersion int            `json:"schemaVersion"`
	LogicalRoot   string         `json:"logicalRoot"`
	Files         []CASFileEntry `json:"files"`
}

// CASCaptureReport extends CaptureReport with deduplication telemetry.
type CASCaptureReport struct {
	CaptureReport
	UploadedBlobs     int
	DeduplicatedBlobs int
	UploadedBytes     int64
	DeduplicatedBytes int64
}

// ContentAddressedAdapter captures and restores project-state directories using
// content-addressed file blobs with single-round-trip batched presence queries
// (store.BatchBlobPresenceStore.FindMissing) when backed by a remote CAS server.
type ContentAddressedAdapter struct {
	BlobStore     store.BlobStore
	Limits        RestoreLimits
	Concurrency   int
	MaxCacheBytes int64
}

func NewContentAddressedAdapter(bs store.BlobStore) *ContentAddressedAdapter {
	return &ContentAddressedAdapter{
		BlobStore:     bs,
		Limits:        DefaultRestoreLimits(),
		Concurrency:   DefaultCASConcurrency,
		MaxCacheBytes: DefaultMaxCASCacheBytes,
	}
}

func (a *ContentAddressedAdapter) workerCount(items int) int {
	n := a.Concurrency
	if n <= 0 {
		n = DefaultCASConcurrency
	}
	if items < n {
		return items
	}
	return n
}

// IsCASArtifact reports whether art is a content-addressed file manifest rather than a ZIP archive.
func IsCASArtifact(art model.StateArtifact) bool {
	return art.Kind == KindCASFileManifest || art.Kind == KindIncrementalHistoryCAS
}

// RestoreMixed dispatches each StateArtifact in req to ContentAddressedAdapter,
// sharded output bundle restore, or ArchiveProjectStateAdapter according to its Kind,
// merging the combined report.
func RestoreMixed(bs store.BlobStore, req RestoreRequest) RestoreReport {
	t0 := time.Now()
	var archiveArts, shardedArts, casArts []model.StateArtifact
	for _, art := range req.Artifacts {
		switch {
		case IsCASArtifact(art):
			casArts = append(casArts, art)
		case IsShardedArtifact(art):
			shardedArts = append(shardedArts, art)
		default:
			archiveArts = append(archiveArts, art)
		}
	}
	merged := RestoreReport{
		RestoredArtifacts: []model.StateArtifact{},
		DeclinedReasons:   map[string]string{},
	}
	mergeInto := func(sub RestoreReport) {
		merged.RestoredArtifacts = append(merged.RestoredArtifacts, sub.RestoredArtifacts...)
		for k, v := range sub.DeclinedReasons {
			merged.DeclinedReasons[k] = v
		}
		merged.RestoredFiles += sub.RestoredFiles
		merged.RestoredBytes += sub.RestoredBytes
	}
	if len(archiveArts) > 0 {
		subReq := req
		subReq.Artifacts = archiveArts
		mergeInto(NewArchiveProjectStateAdapter(bs).Restore(subReq))
	}
	if len(shardedArts) > 0 {
		subReq := req
		subReq.Artifacts = shardedArts
		mergeInto(NewArchiveProjectStateAdapter(bs).RestoreSharded(subReq))
	}
	if len(casArts) > 0 {
		subReq := req
		subReq.Artifacts = casArts
		mergeInto(NewContentAddressedAdapter(bs).Restore(subReq))
	}
	merged.DurationMs = time.Since(t0).Milliseconds()
	return merged
}
