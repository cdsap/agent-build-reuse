package projectstate

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

const (
	KindCASFileManifest       = "CAS_FILE_MANIFEST"
	KindIncrementalHistoryCAS = "INCREMENTAL_HISTORY_CAS_MANIFEST"
	DefaultCASConcurrency     = 16
)

// CASFileEntry describes one regular file stored by SHA-256 content digest.
type CASFileEntry struct {
	Path       string `json:"path"`
	BlobDigest string `json:"blobDigest"`
	SizeBytes  int64  `json:"sizeBytes"`
	Executable bool   `json:"executable,omitempty"`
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
	BlobStore   store.BlobStore
	Limits      RestoreLimits
	Concurrency int
}

func NewContentAddressedAdapter(bs store.BlobStore) *ContentAddressedAdapter {
	return &ContentAddressedAdapter{
		BlobStore:   bs,
		Limits:      DefaultRestoreLimits(),
		Concurrency: DefaultCASConcurrency,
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

// RestoreMixed dispatches each StateArtifact in req to ContentAddressedAdapter or
// ArchiveProjectStateAdapter according to its Kind, merging the combined report.
func RestoreMixed(bs store.BlobStore, req RestoreRequest) RestoreReport {
	t0 := time.Now()
	var archiveArts, casArts []model.StateArtifact
	for _, art := range req.Artifacts {
		if IsCASArtifact(art) {
			casArts = append(casArts, art)
		} else {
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
	if len(casArts) > 0 {
		subReq := req
		subReq.Artifacts = casArts
		mergeInto(NewContentAddressedAdapter(bs).Restore(subReq))
	}
	merged.DurationMs = time.Since(t0).Milliseconds()
	return merged
}

func (a *ContentAddressedAdapter) Capture(req CaptureRequest) (CASCaptureReport, error) {
	t0 := time.Now()
	wsAbs, err := filepath.Abs(req.WorkspaceDir)
	if err != nil {
		return CASCaptureReport{}, err
	}
	wsAbs = filepath.Clean(wsAbs)
	wsDigest := model.SHA256String(wsAbs)

	profile := req.Profile
	if profile == "" {
		profile = ProfileOutputsOnly
	}
	seenPaths := map[string]bool{}
	sortedPaths := make([]string, 0, len(req.AllowedLogicalPaths))
	for _, p := range req.AllowedLogicalPaths {
		if !seenPaths[p] {
			seenPaths[p] = true
			sortedPaths = append(sortedPaths, p)
		}
	}
	sort.Strings(sortedPaths)

	rep := CASCaptureReport{
		CaptureReport: CaptureReport{
			Artifacts:    []model.StateArtifact{},
			SkippedPaths: map[string]string{},
		},
	}

	type scannedRoot struct {
		logicalPath string
		isHist      bool
		entries     []CASFileEntry
	}

	var roots []scannedRoot
	blobPayloads := map[string][]byte{}

	for _, rawLogical := range sortedPaths {
		logicalPath, targetPath, isHist, excludeKt, skipReason := validateCaptureRoot(wsAbs, rawLogical, profile, req)
		if skipReason != "" {
			key := logicalPath
			if key == "" {
				key = rawLogical
			}
			rep.SkippedPaths[key] = skipReason
			continue
		}

		entries, payloads, err := scanCASRoot(wsAbs, targetPath, isHist, excludeKt)
		if err != nil {
			return CASCaptureReport{}, err
		}
		for d, data := range payloads {
			blobPayloads[d] = data
		}
		roots = append(roots, scannedRoot{
			logicalPath: logicalPath,
			isHist:      isHist,
			entries:     entries,
		})
	}

	// Single-round-trip batched presence query across ALL unique file digests
	uniqueDigests := make([]string, 0, len(blobPayloads))
	for d := range blobPayloads {
		uniqueDigests = append(uniqueDigests, d)
	}
	sort.Strings(uniqueDigests)

	missingSet, err := a.findMissingDigests(uniqueDigests)
	if err != nil {
		return CASCaptureReport{}, err
	}

	var toUpload []string
	for _, d := range uniqueDigests {
		data := blobPayloads[d]
		if !missingSet[d] {
			rep.DeduplicatedBlobs++
			rep.DeduplicatedBytes += int64(len(data))
			continue
		}
		toUpload = append(toUpload, d)
	}

	if len(toUpload) > 0 {
		workers := a.workerCount(len(toUpload))
		jobCh := make(chan string, len(toUpload))
		for _, d := range toUpload {
			jobCh <- d
		}
		close(jobCh)

		var (
			wg            sync.WaitGroup
			errMu         sync.Mutex
			firstErr      error
			uploadedBlobs atomic.Int64
			uploadedBytes atomic.Int64
		)
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for d := range jobCh {
					errMu.Lock()
					failed := firstErr != nil
					errMu.Unlock()
					if failed {
						return
					}
					data := blobPayloads[d]
					if _, err := a.BlobStore.Put(data); err != nil {
						errMu.Lock()
						if firstErr == nil {
							firstErr = err
						}
						errMu.Unlock()
						return
					}
					uploadedBlobs.Add(1)
					uploadedBytes.Add(int64(len(data)))
				}
			}()
		}
		wg.Wait()
		if firstErr != nil {
			return CASCaptureReport{}, firstErr
		}
		rep.UploadedBlobs += int(uploadedBlobs.Load())
		rep.UploadedBytes += uploadedBytes.Load()
	}

	for _, root := range roots {
		manifest := CASFileManifest{
			SchemaVersion: model.SchemaVersionV1,
			LogicalRoot:   root.logicalPath,
			Files:         root.entries,
		}
		if manifest.Files == nil {
			manifest.Files = []CASFileEntry{}
		}
		manifestBytes, err := model.CanonicalMarshal(manifest)
		if err != nil {
			return CASCaptureReport{}, err
		}
		ref, err := a.BlobStore.Put(manifestBytes)
		if err != nil {
			return CASCaptureReport{}, err
		}

		kind := KindCASFileManifest
		if root.isHist {
			kind = KindIncrementalHistoryCAS
		}
		compat := req.Compatibility
		if compat.PluginVersions == nil {
			compat.PluginVersions = map[string]string{}
		}
		if root.isHist {
			compat.RequiresSameWorkspacePath = true
			compat.WorkspacePathDigest = model.StrPtr(wsDigest)
		}

		rep.Artifacts = append(rep.Artifacts, model.StateArtifact{
			SchemaVersion: model.SchemaVersionV1,
			Kind:          kind,
			Profile:       profile,
			LogicalPath:   root.logicalPath,
			BlobDigest:    ref.Digest,
			SizeBytes:     ref.SizeBytes,
			Compatibility: compat,
		})
		for _, e := range root.entries {
			rep.TotalFiles++
			rep.TotalUncompressedBytes += e.SizeBytes
		}
		rep.TotalCompressedBytes += ref.SizeBytes
	}
	rep.TotalCompressedBytes += rep.UploadedBytes
	rep.DurationMs = time.Since(t0).Milliseconds()
	return rep, nil
}

func (a *ContentAddressedAdapter) Restore(req RestoreRequest) RestoreReport {
	t0 := time.Now()
	wsAbs, _ := filepath.Abs(req.WorkspaceDir)
	wsAbs = filepath.Clean(wsAbs)
	curWsDigest := model.SHA256String(wsAbs)

	rep := RestoreReport{
		RestoredArtifacts: []model.StateArtifact{},
		DeclinedReasons:   map[string]string{},
	}

	blobCache := map[string][]byte{}

	for _, art := range req.Artifacts {
		logicalPath, err := model.RequireValidLogicalPath(art.LogicalPath)
		if err != nil {
			rep.DeclinedReasons[art.LogicalPath] = "INVALID_LOGICAL_PATH: " + err.Error()
			continue
		}
		if isProtectedSourceRoot(logicalPath) {
			rep.DeclinedReasons[logicalPath] = "COLLIDES_WITH_PROTECTED_SOURCE_ROOT"
			continue
		}
		if reason := CheckArtifactCompatibility(art, req.CurrentCompatibility, curWsDigest, req.AllowExperimentalHistory); reason != "" {
			rep.DeclinedReasons[logicalPath] = reason
			continue
		}
		manifestBytes, err := a.BlobStore.Get(art.BlobDigest)
		if err != nil {
			if errors.Is(err, model.ErrCorruptedBlob) {
				rep.DeclinedReasons[logicalPath] = "CORRUPTED_BLOB: " + err.Error()
			} else {
				rep.DeclinedReasons[logicalPath] = "BLOB_READ_ERROR: " + err.Error()
			}
			continue
		}
		if manifestBytes == nil {
			rep.DeclinedReasons[logicalPath] = "BLOB_MISSING"
			continue
		}
		manifest, err := model.DecodeVersioned[CASFileManifest](manifestBytes, model.SchemaVersionV1)
		if err != nil {
			rep.DeclinedReasons[logicalPath] = "MANIFEST_CORRUPT: " + err.Error()
			continue
		}

		files, nbytes, rejectReason := a.restoreManifestTransactionally(wsAbs, logicalPath, manifest, blobCache)
		if rejectReason != "" {
			rep.DeclinedReasons[logicalPath] = rejectReason
			continue
		}
		rep.RestoredArtifacts = append(rep.RestoredArtifacts, art)
		rep.RestoredFiles += files
		rep.RestoredBytes += nbytes
	}

	rep.DurationMs = time.Since(t0).Milliseconds()
	return rep
}

func (a *ContentAddressedAdapter) findMissingDigests(digests []string) (map[string]bool, error) {
	if len(digests) == 0 {
		return map[string]bool{}, nil
	}
	if batchStore, ok := a.BlobStore.(store.BatchBlobPresenceStore); ok {
		return batchStore.FindMissing(digests)
	}
	missing := make(map[string]bool, len(digests))
	for _, d := range digests {
		exists, err := a.BlobStore.Exists(d)
		if err != nil {
			return nil, err
		}
		if !exists {
			missing[d] = true
		}
	}
	return missing, nil
}

func (a *ContentAddressedAdapter) restoreManifestTransactionally(wsAbs, ownedLogicalRoot string, manifest CASFileManifest, blobCache map[string][]byte) (int, int64, string) {
	ownedTarget := filepath.Clean(filepath.Join(wsAbs, filepath.FromSlash(ownedLogicalRoot)))
	if !isSubPath(wsAbs, ownedTarget) {
		return 0, 0, "OWNED_ROOT_ESCAPES_WORKSPACE"
	}
	if len(manifest.Files) > a.Limits.MaxEntriesPerArtifact {
		return 0, 0, "ARCHIVE_ENTRY_LIMIT_EXCEEDED"
	}

	stagingRoot, err := os.MkdirTemp("", "abr-cas-restore-*")
	if err != nil {
		return 0, 0, "STAGING_DIR_ERROR: " + err.Error()
	}
	defer os.RemoveAll(stagingRoot)

	// Pre-validate all manifest paths and collect unique uncached blob digests BEFORE downloading.
	var toFetch []string
	seenFetch := map[string]bool{}
	for _, entry := range manifest.Files {
		if _, err := model.RequireValidLogicalPath(entry.Path); err != nil {
			return 0, 0, "PATH_TRAVERSAL: " + entry.Path
		}
		if isProtectedSourceRoot(entry.Path) {
			return 0, 0, "PROTECTED_SOURCE_COLLISION: " + entry.Path
		}
		if entry.Path != ownedLogicalRoot && !strings.HasPrefix(entry.Path, ownedLogicalRoot+"/") {
			return 0, 0, fmt.Sprintf("OUTSIDE_OWNED_ROOT: %s not under %s", entry.Path, ownedLogicalRoot)
		}
		if _, cached := blobCache[entry.BlobDigest]; !cached && !seenFetch[entry.BlobDigest] {
			seenFetch[entry.BlobDigest] = true
			toFetch = append(toFetch, entry.BlobDigest)
		}
	}

	if len(toFetch) > 0 {
		workers := a.workerCount(len(toFetch))
		jobCh := make(chan string, len(toFetch))
		for _, d := range toFetch {
			jobCh <- d
		}
		close(jobCh)

		var (
			wg           sync.WaitGroup
			mu           sync.Mutex
			rejectReason string
		)
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for d := range jobCh {
					mu.Lock()
					aborted := rejectReason != ""
					mu.Unlock()
					if aborted {
						return
					}
					data, err := a.BlobStore.Get(d)
					mu.Lock()
					if rejectReason != "" {
						mu.Unlock()
						return
					}
					if err != nil {
						if errors.Is(err, model.ErrCorruptedBlob) {
							rejectReason = "CORRUPTED_BLOB: " + err.Error()
						} else {
							rejectReason = "BLOB_READ_ERROR: " + err.Error()
						}
						mu.Unlock()
						return
					}
					if data == nil {
						rejectReason = "BLOB_MISSING: " + d
						mu.Unlock()
						return
					}
					blobCache[d] = data
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
		if rejectReason != "" {
			return 0, 0, rejectReason
		}
	}

	var totalBytes int64
	for _, entry := range manifest.Files {
		data := blobCache[entry.BlobDigest]
		totalBytes += int64(len(data))
		if totalBytes > a.Limits.MaxUncompressedBytesPerArtifact {
			return 0, 0, "SIZE_BOMB_LIMIT_EXCEEDED"
		}
		dest := filepath.Clean(filepath.Join(stagingRoot, filepath.FromSlash(entry.Path)))
		if !isSubPath(stagingRoot, dest) {
			return 0, 0, "STAGING_ESCAPE: " + entry.Path
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return 0, 0, "MKDIR_FAILED: " + err.Error()
		}
		mode := os.FileMode(0o644)
		if entry.Executable {
			mode = 0o755
		}
		if err := os.WriteFile(dest, data, mode); err != nil {
			return 0, 0, "WRITE_FAILED: " + err.Error()
		}
	}

	if reject := installStagedRootTransactionally(stagingRoot, ownedLogicalRoot, ownedTarget); reject != "" {
		return 0, 0, reject
	}
	return len(manifest.Files), totalBytes, ""
}

func scanCASRoot(wsAbs, targetPath string, isHistoryRoot, excludeKotlinIc bool) ([]CASFileEntry, map[string][]byte, error) {
	var paths []string
	err := filepath.WalkDir(targetPath, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&os.ModeSymlink != 0 || d.IsDir() {
			return nil
		}
		paths = append(paths, p)
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	sort.Strings(paths)

	var entries []CASFileEntry
	payloads := map[string][]byte{}
	for _, p := range paths {
		rel, err := filepath.Rel(wsAbs, p)
		if err != nil {
			return nil, nil, err
		}
		rel = filepath.ToSlash(rel)
		if isExcludedFile(rel, isHistoryRoot, excludeKotlinIc) {
			continue
		}
		info, err := os.Lstat(p)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return nil, nil, err
		}
		digest := model.SHA256Bytes(data)
		payloads[digest] = data
		entries = append(entries, CASFileEntry{
			Path:       rel,
			BlobDigest: digest,
			SizeBytes:  int64(len(data)),
			Executable: info.Mode().Perm()&0o111 != 0,
		})
	}
	return entries, payloads, nil
}
