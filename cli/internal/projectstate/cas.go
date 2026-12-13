package projectstate

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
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
	DefaultCASConcurrency     = 32
	DefaultMaxCASCacheBytes   = 64 * 1024 * 1024 // 64 MiB in-memory cap before spilling to workspace tmp
	casBatchUploadMaxBlobs    = 256
	casBatchUploadMaxBytes    = 4 * 1024 * 1024 // 4 MiB uncompressed per batch PUT
	casBatchDownloadMaxBlobs  = 256
	casBatchWorkerConcurrency = 8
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

	type validCASRoot struct {
		logicalPath string
		targetPath  string
		isHist      bool
		excludeKt   bool
	}
	var validRoots []validCASRoot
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
		validRoots = append(validRoots, validCASRoot{
			logicalPath: logicalPath,
			targetPath:  targetPath,
			isHist:      isHist,
			excludeKt:   excludeKt,
		})
	}

	type casSourceFile struct {
		path string
		size int64
	}
	var roots []scannedRoot
	blobSources := map[string]casSourceFile{}

	if len(validRoots) > 0 {
		type scanOutcome struct {
			entries []CASFileEntry
			sources map[string]casSourceFile
		}
		outcomes := make([]scanOutcome, len(validRoots))
		scanWorkers := runtime.NumCPU() * 2
		if scanWorkers < 4 {
			scanWorkers = 4
		}
		if len(validRoots) < scanWorkers {
			scanWorkers = len(validRoots)
		}
		jobCh := make(chan int, len(validRoots))
		for i := range validRoots {
			jobCh <- i
		}
		close(jobCh)

		var (
			wg       sync.WaitGroup
			errMu    sync.Mutex
			firstErr error
		)
		for w := 0; w < scanWorkers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for idx := range jobCh {
					errMu.Lock()
					failed := firstErr != nil
					errMu.Unlock()
					if failed {
						return
					}
					vr := validRoots[idx]
					entries, srcPaths, err := scanCASRoot(wsAbs, vr.targetPath, vr.isHist, vr.excludeKt)
					if err != nil {
						errMu.Lock()
						if firstErr == nil {
							firstErr = err
						}
						errMu.Unlock()
						return
					}
					srcs := make(map[string]casSourceFile, len(srcPaths))
					for d, sf := range srcPaths {
						srcs[d] = casSourceFile{path: sf.path, size: sf.size}
					}
					outcomes[idx] = scanOutcome{entries: entries, sources: srcs}
				}
			}()
		}
		wg.Wait()
		if firstErr != nil {
			return CASCaptureReport{}, firstErr
		}
		for idx, vr := range validRoots {
			oc := outcomes[idx]
			for d, sf := range oc.sources {
				blobSources[d] = sf
			}
			roots = append(roots, scannedRoot{
				logicalPath: vr.logicalPath,
				isHist:      vr.isHist,
				entries:     oc.entries,
			})
		}
	}

	// Single-round-trip batched presence query across ALL unique file digests
	uniqueDigests := make([]string, 0, len(blobSources))
	for d := range blobSources {
		uniqueDigests = append(uniqueDigests, d)
	}
	sort.Strings(uniqueDigests)

	missingSet, err := a.findMissingDigests(uniqueDigests)
	if err != nil {
		return CASCaptureReport{}, err
	}

	var toUpload []string
	for _, d := range uniqueDigests {
		sf := blobSources[d]
		if !missingSet[d] {
			rep.DeduplicatedBlobs++
			rep.DeduplicatedBytes += sf.size
			continue
		}
		toUpload = append(toUpload, d)
	}

	if len(toUpload) > 0 {
		batchStore, hasBatch := a.BlobStore.(store.BatchBlobTransferStore)
		if hasBatch {
			// Group small/medium files into size-capped batches for compressed batch-put;
			// upload oversized individual files directly via single-blob streaming Put.
			var (
				batches    [][]string
				curBatch   []string
				curBytes   int64
				oversized  []string
			)
			for _, d := range toUpload {
				sz := blobSources[d].size
				if sz > casBatchUploadMaxBytes {
					oversized = append(oversized, d)
					continue
				}
				if len(curBatch) >= casBatchUploadMaxBlobs || (len(curBatch) > 0 && curBytes+sz > casBatchUploadMaxBytes) {
					batches = append(batches, curBatch)
					curBatch = nil
					curBytes = 0
				}
				curBatch = append(curBatch, d)
				curBytes += sz
			}
			if len(curBatch) > 0 {
				batches = append(batches, curBatch)
			}

			var (
				wg            sync.WaitGroup
				errMu         sync.Mutex
				firstErr      error
				uploadedBlobs atomic.Int64
				uploadedBytes atomic.Int64
			)
			if len(batches) > 0 {
				workers := casBatchWorkerConcurrency
				if len(batches) < workers {
					workers = len(batches)
				}
				bCh := make(chan []string, len(batches))
				for _, b := range batches {
					bCh <- b
				}
				close(bCh)
				for i := 0; i < workers; i++ {
					wg.Add(1)
					go func() {
						defer wg.Done()
						for batchDigests := range bCh {
							errMu.Lock()
							failed := firstErr != nil
							errMu.Unlock()
							if failed {
								return
							}
							payloads := make(map[string][]byte, len(batchDigests))
							var bBytes int64
							for _, d := range batchDigests {
								sf := blobSources[d]
								data, err := os.ReadFile(sf.path)
								if err != nil {
									errMu.Lock()
									if firstErr == nil {
										firstErr = err
									}
									errMu.Unlock()
									return
								}
								payloads[d] = data
								bBytes += int64(len(data))
							}
							if err := batchStore.PutBatch(payloads); err != nil {
								errMu.Lock()
								if firstErr == nil {
									firstErr = err
								}
								errMu.Unlock()
								return
							}
							uploadedBlobs.Add(int64(len(batchDigests)))
							uploadedBytes.Add(bBytes)
						}
					}()
				}
				wg.Wait()
			}
			if firstErr != nil {
				return CASCaptureReport{}, firstErr
			}
			if len(oversized) > 0 {
				streamingStore, hasStream := a.BlobStore.(store.StreamingBlobStore)
				for _, d := range oversized {
					sf := blobSources[d]
					var putErr error
					if hasStream {
						f, err := os.Open(sf.path)
						if err != nil {
							putErr = err
						} else {
							_, putErr = streamingStore.PutStream(f, d, sf.size)
							_ = f.Close()
						}
					} else {
						data, err := os.ReadFile(sf.path)
						if err != nil {
							putErr = err
						} else {
							_, putErr = a.BlobStore.Put(data)
						}
					}
					if putErr != nil {
						return CASCaptureReport{}, putErr
					}
					uploadedBlobs.Add(1)
					uploadedBytes.Add(sf.size)
				}
			}
			rep.UploadedBlobs += int(uploadedBlobs.Load())
			rep.UploadedBytes += uploadedBytes.Load()
		} else {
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
			streamingStore, hasStream := a.BlobStore.(store.StreamingBlobStore)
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
						sf := blobSources[d]
						var putErr error
						if hasStream {
							f, err := os.Open(sf.path)
							if err != nil {
								putErr = err
							} else {
								_, putErr = streamingStore.PutStream(f, d, sf.size)
								_ = f.Close()
							}
						} else {
							data, err := os.ReadFile(sf.path)
							if err != nil {
								putErr = err
							} else {
								_, putErr = a.BlobStore.Put(data)
							}
						}
						if putErr != nil {
							errMu.Lock()
							if firstErr == nil {
								firstErr = putErr
							}
							errMu.Unlock()
							return
						}
						uploadedBlobs.Add(1)
						uploadedBytes.Add(sf.size)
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
	}

	if len(roots) > 0 {
		type manifestResult struct {
			artifact model.StateArtifact
			files    int
			bytes    int64
			manBytes int64
		}
		results := make([]manifestResult, len(roots))
		workers := a.workerCount(len(roots))
		jobCh := make(chan int, len(roots))
		for i := range roots {
			jobCh <- i
		}
		close(jobCh)

		var (
			wg       sync.WaitGroup
			errMu    sync.Mutex
			firstErr error
		)
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for idx := range jobCh {
					errMu.Lock()
					failed := firstErr != nil
					errMu.Unlock()
					if failed {
						return
					}
					root := roots[idx]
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
						errMu.Lock()
						if firstErr == nil {
							firstErr = err
						}
						errMu.Unlock()
						return
					}
					ref, err := a.BlobStore.Put(manifestBytes)
					if err != nil {
						errMu.Lock()
						if firstErr == nil {
							firstErr = err
						}
						errMu.Unlock()
						return
					}

					kind := KindCASFileManifest
					if root.isHist {
						kind = KindIncrementalHistoryCAS
					}
					compat := req.Compatibility
					compat.PluginVersions = make(map[string]string, len(req.Compatibility.PluginVersions))
					for k, v := range req.Compatibility.PluginVersions {
						compat.PluginVersions[k] = v
					}
					if root.isHist {
						compat.RequiresSameWorkspacePath = true
						compat.WorkspacePathDigest = model.StrPtr(wsDigest)
					}

					var totalBytes int64
					for _, e := range root.entries {
						totalBytes += e.SizeBytes
					}
					results[idx] = manifestResult{
						artifact: model.StateArtifact{
							SchemaVersion: model.SchemaVersionV1,
							Kind:          kind,
							Profile:       profile,
							LogicalPath:   root.logicalPath,
							BlobDigest:    ref.Digest,
							SizeBytes:     ref.SizeBytes,
							Compatibility: compat,
						},
						files:    len(root.entries),
						bytes:    totalBytes,
						manBytes: ref.SizeBytes,
					}
				}
			}()
		}
		wg.Wait()
		if firstErr != nil {
			return CASCaptureReport{}, firstErr
		}
		for _, res := range results {
			rep.Artifacts = append(rep.Artifacts, res.artifact)
			rep.TotalFiles += res.files
			rep.TotalUncompressedBytes += res.bytes
			rep.TotalCompressedBytes += res.manBytes
		}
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

	type validArt struct {
		art         model.StateArtifact
		logicalPath string
	}
	var valid []validArt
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
		valid = append(valid, validArt{art: art, logicalPath: logicalPath})
	}

	// Stage 1: Concurrently fetch all CASFileManifest JSON blobs.
	type fetchedManifest struct {
		data []byte
		err  error
	}
	fetchedManifests := make([]fetchedManifest, len(valid))
	if len(valid) > 0 {
		workers := a.workerCount(len(valid))
		jobCh := make(chan int, len(valid))
		for i := range valid {
			jobCh <- i
		}
		close(jobCh)
		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for idx := range jobCh {
					data, err := a.BlobStore.Get(valid[idx].art.BlobDigest)
					fetchedManifests[idx] = fetchedManifest{data: data, err: err}
				}
			}()
		}
		wg.Wait()
	}

	type decodedArt struct {
		art         model.StateArtifact
		logicalPath string
		manifest    CASFileManifest
	}
	var decoded []decodedArt
	uniqueFileDigests := []string{}
	seenFileDigests := map[string]bool{}

	for idx, va := range valid {
		fm := fetchedManifests[idx]
		if fm.err != nil {
			if errors.Is(fm.err, model.ErrCorruptedBlob) {
				rep.DeclinedReasons[va.logicalPath] = "CORRUPTED_BLOB: " + fm.err.Error()
			} else {
				rep.DeclinedReasons[va.logicalPath] = "BLOB_READ_ERROR: " + fm.err.Error()
			}
			continue
		}
		if fm.data == nil {
			rep.DeclinedReasons[va.logicalPath] = "BLOB_MISSING"
			continue
		}
		manifest, err := model.DecodeVersioned[CASFileManifest](fm.data, model.SchemaVersionV1)
		if err != nil {
			rep.DeclinedReasons[va.logicalPath] = "MANIFEST_CORRUPT: " + err.Error()
			continue
		}
		if reason := validateManifestPaths(va.logicalPath, manifest, a.Limits); reason != "" {
			rep.DeclinedReasons[va.logicalPath] = reason
			continue
		}
		decoded = append(decoded, decodedArt{
			art:         va.art,
			logicalPath: va.logicalPath,
			manifest:    manifest,
		})
		for _, entry := range manifest.Files {
			if !seenFileDigests[entry.BlobDigest] {
				seenFileDigests[entry.BlobDigest] = true
				uniqueFileDigests = append(uniqueFileDigests, entry.BlobDigest)
			}
		}
	}

	// Stage 2: Concurrently pre-fetch ALL unique file blobs into a bounded-RAM spill pool.
	maxMem := a.MaxCacheBytes
	if maxMem <= 0 {
		maxMem = DefaultMaxCASCacheBytes
	}
	pool, cleanupPool, poolErr := newRestoreBlobPool(wsAbs, maxMem)
	if poolErr != nil {
		for _, da := range decoded {
			rep.DeclinedReasons[da.logicalPath] = "STAGING_DIR_ERROR: " + poolErr.Error()
		}
		rep.DurationMs = time.Since(t0).Milliseconds()
		return rep
	}
	defer cleanupPool()

	refCounts := make(map[string]int, len(uniqueFileDigests))
	for _, da := range decoded {
		for _, entry := range da.manifest.Files {
			refCounts[entry.BlobDigest]++
		}
	}
	pool.SetRefCounts(refCounts)

	if len(uniqueFileDigests) > 0 {
		if batchStore, hasBatch := a.BlobStore.(store.BatchBlobTransferStore); hasBatch {
			var chunks [][]string
			for i := 0; i < len(uniqueFileDigests); i += casBatchDownloadMaxBlobs {
				end := i + casBatchDownloadMaxBlobs
				if end > len(uniqueFileDigests) {
					end = len(uniqueFileDigests)
				}
				chunks = append(chunks, uniqueFileDigests[i:end])
			}
			workers := casBatchWorkerConcurrency
			if len(chunks) < workers {
				workers = len(chunks)
			}
			cCh := make(chan []string, len(chunks))
			for _, ch := range chunks {
				cCh <- ch
			}
			close(cCh)
			var wg sync.WaitGroup
			for w := 0; w < workers; w++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for ch := range cCh {
						gotMap, err := batchStore.GetBatch(ch)
						if err != nil {
							// Isolate per-digest errors (e.g. a single corrupted blob) without tainting sibling manifests.
							for _, d := range ch {
								data, gerr := a.BlobStore.Get(d)
								pool.Put(d, data, gerr)
							}
							continue
						}
						for _, d := range ch {
							if data, ok := gotMap[d]; ok {
								pool.Put(d, data, nil)
							}
						}
					}
				}()
			}
			wg.Wait()
		} else {
			workers := a.workerCount(len(uniqueFileDigests))
			jobCh := make(chan string, len(uniqueFileDigests))
			for _, d := range uniqueFileDigests {
				jobCh <- d
			}
			close(jobCh)
			var wg sync.WaitGroup
			for w := 0; w < workers; w++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for d := range jobCh {
						data, err := a.BlobStore.Get(d)
						pool.Put(d, data, err)
					}
				}()
			}
			wg.Wait()
		}
	}

	// Stage 3: Stage and transactionally install validated manifests concurrently across disjoint roots.
	type casRestoreOutcome struct {
		files        int
		nbytes       int64
		rejectReason string
	}
	outcomes := make([]casRestoreOutcome, len(decoded))
	if len(decoded) > 0 {
		logicalPaths := make([]string, len(decoded))
		for i, da := range decoded {
			logicalPaths[i] = da.logicalPath
		}
		installOne := func(idx int) {
			da := decoded[idx]
			files, nbytes, rejectReason := a.restoreManifestTransactionally(wsAbs, da.logicalPath, da.manifest, pool)
			outcomes[idx] = casRestoreOutcome{files: files, nbytes: nbytes, rejectReason: rejectReason}
		}
		if hasOverlappingRoots(logicalPaths) {
			for idx := range decoded {
				installOne(idx)
			}
		} else {
			installWorkers := runtime.NumCPU() * 2
			if installWorkers < 4 {
				installWorkers = 4
			}
			if len(decoded) < installWorkers {
				installWorkers = len(decoded)
			}
			jobCh := make(chan int, len(decoded))
			for i := range decoded {
				jobCh <- i
			}
			close(jobCh)
			var wg sync.WaitGroup
			for w := 0; w < installWorkers; w++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for idx := range jobCh {
						installOne(idx)
					}
				}()
			}
			wg.Wait()
		}
	}
	for idx, da := range decoded {
		oc := outcomes[idx]
		if oc.rejectReason != "" {
			rep.DeclinedReasons[da.logicalPath] = oc.rejectReason
			continue
		}
		rep.RestoredArtifacts = append(rep.RestoredArtifacts, da.art)
		rep.RestoredFiles += oc.files
		rep.RestoredBytes += oc.nbytes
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

func validateManifestPaths(ownedLogicalRoot string, manifest CASFileManifest, limits RestoreLimits) string {
	if len(manifest.Files) > limits.MaxEntriesPerArtifact {
		return "ARCHIVE_ENTRY_LIMIT_EXCEEDED"
	}
	for _, entry := range manifest.Files {
		if _, err := model.RequireValidLogicalPath(entry.Path); err != nil {
			return "PATH_TRAVERSAL: " + entry.Path
		}
		if isProtectedSourceRoot(entry.Path) {
			return "PROTECTED_SOURCE_COLLISION: " + entry.Path
		}
		if entry.Path != ownedLogicalRoot && !strings.HasPrefix(entry.Path, ownedLogicalRoot+"/") {
			return fmt.Sprintf("OUTSIDE_OWNED_ROOT: %s not under %s", entry.Path, ownedLogicalRoot)
		}
	}
	return ""
}

// restoreBlobPool bounds in-memory CAS blob caching to maxMemBytes, transparently
// spilling overflow blobs to workspace-local temporary files and evicting entries
// once all referencing manifests have consumed them.
type restoreBlobPool struct {
	mu          sync.Mutex
	maxMemBytes int64
	memUsed     int64
	spillDir    string
	memBlobs    map[string][]byte
	spillFiles  map[string]string
	blobSizes   map[string]int64
	blobErrs    map[string]error
	refCounts   map[string]int
	spilledCnt  atomic.Int64
}

func newRestoreBlobPool(wsAbs string, maxMemBytes int64) (*restoreBlobPool, func(), error) {
	dir, cleanup, err := workspaceTempDir(wsAbs, "abr-cas-pool-*")
	if err != nil {
		return nil, func() {}, err
	}
	return &restoreBlobPool{
		maxMemBytes: maxMemBytes,
		spillDir:    dir,
		memBlobs:    map[string][]byte{},
		spillFiles:  map[string]string{},
		blobSizes:   map[string]int64{},
		blobErrs:    map[string]error{},
		refCounts:   map[string]int{},
	}, cleanup, nil
}

func (p *restoreBlobPool) SetRefCounts(counts map[string]int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.refCounts = counts
}

func (p *restoreBlobPool) Put(digest string, data []byte, err error) {
	if err != nil {
		p.mu.Lock()
		p.blobErrs[digest] = err
		p.mu.Unlock()
		return
	}
	if data == nil {
		return
	}
	sz := int64(len(data))
	p.mu.Lock()
	if p.memUsed+sz <= p.maxMemBytes {
		p.memBlobs[digest] = data
		p.blobSizes[digest] = sz
		p.memUsed += sz
		p.mu.Unlock()
		return
	}
	p.mu.Unlock()

	hexPart, herr := model.SHA256Hex(digest)
	if herr != nil {
		hexPart = model.SHA256String(digest)
	}
	spillPath := filepath.Join(p.spillDir, hexPart)
	if werr := os.WriteFile(spillPath, data, 0o600); werr != nil {
		p.mu.Lock()
		p.blobErrs[digest] = werr
		p.mu.Unlock()
		return
	}
	p.spilledCnt.Add(1)
	p.mu.Lock()
	p.spillFiles[digest] = spillPath
	p.blobSizes[digest] = sz
	p.mu.Unlock()
}

func (p *restoreBlobPool) WriteToFile(digest, dest string, mode os.FileMode) (int64, string) {
	p.mu.Lock()
	if err, hasErr := p.blobErrs[digest]; hasErr {
		p.mu.Unlock()
		if errors.Is(err, model.ErrCorruptedBlob) {
			return 0, "CORRUPTED_BLOB: " + err.Error()
		}
		return 0, "BLOB_READ_ERROR: " + err.Error()
	}
	memData, inMem := p.memBlobs[digest]
	spillPath, inSpill := p.spillFiles[digest]
	sz := p.blobSizes[digest]
	p.mu.Unlock()

	if !inMem && !inSpill {
		return 0, "BLOB_MISSING: " + digest
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return 0, "MKDIR_FAILED: " + err.Error()
	}
	if inMem {
		if err := os.WriteFile(dest, memData, mode); err != nil {
			return 0, "WRITE_FAILED: " + err.Error()
		}
	} else {
		in, err := os.Open(spillPath)
		if err != nil {
			return 0, "BLOB_READ_ERROR: " + err.Error()
		}
		out, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
		if err != nil {
			_ = in.Close()
			return 0, "WRITE_FAILED: " + err.Error()
		}
		_, copyErr := io.Copy(out, in)
		closeErr := out.Close()
		_ = in.Close()
		if copyErr != nil {
			return 0, "WRITE_FAILED: " + copyErr.Error()
		}
		if closeErr != nil {
			return 0, "WRITE_FAILED: " + closeErr.Error()
		}
	}

	p.release(digest)
	return sz, ""
}

func (p *restoreBlobPool) release(digest string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.refCounts[digest] > 0 {
		p.refCounts[digest]--
	}
	if p.refCounts[digest] == 0 {
		if b, ok := p.memBlobs[digest]; ok {
			p.memUsed -= int64(len(b))
			delete(p.memBlobs, digest)
		}
		if sp, ok := p.spillFiles[digest]; ok {
			_ = os.Remove(sp)
			delete(p.spillFiles, digest)
		}
	}
}

func (a *ContentAddressedAdapter) restoreManifestTransactionally(wsAbs, ownedLogicalRoot string, manifest CASFileManifest, pool *restoreBlobPool) (int, int64, string) {
	ownedTarget := filepath.Clean(filepath.Join(wsAbs, filepath.FromSlash(ownedLogicalRoot)))
	if !isSubPath(wsAbs, ownedTarget) {
		return 0, 0, "OWNED_ROOT_ESCAPES_WORKSPACE"
	}
	if reason := validateManifestPaths(ownedLogicalRoot, manifest, a.Limits); reason != "" {
		return 0, 0, reason
	}

	stagingRoot, cleanupStaging, err := workspaceTempDir(wsAbs, "abr-cas-restore-*")
	if err != nil {
		return 0, 0, "STAGING_DIR_ERROR: " + err.Error()
	}
	defer cleanupStaging()

	var totalBytes int64
	for _, entry := range manifest.Files {
		dest := filepath.Clean(filepath.Join(stagingRoot, filepath.FromSlash(entry.Path)))
		if !isSubPath(stagingRoot, dest) {
			return 0, 0, "STAGING_ESCAPE: " + entry.Path
		}
		mode := os.FileMode(0o644)
		if entry.Executable {
			mode = 0o755
		}
		n, rejectReason := pool.WriteToFile(entry.BlobDigest, dest, mode)
		if rejectReason != "" {
			return 0, 0, rejectReason
		}
		totalBytes += n
		if totalBytes > a.Limits.MaxUncompressedBytesPerArtifact {
			return 0, 0, "SIZE_BOMB_LIMIT_EXCEEDED"
		}
	}

	if reject := installStagedRootTransactionally(wsAbs, stagingRoot, ownedLogicalRoot, ownedTarget); reject != "" {
		return 0, 0, reject
	}
	return len(manifest.Files), totalBytes, ""
}

type scannedFileMeta struct {
	path string
	size int64
}

func hashFileStreaming(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return model.SHA256Prefix + hex.EncodeToString(h.Sum(nil)), n, nil
}

func scanCASRoot(wsAbs, targetPath string, isHistoryRoot, excludeKotlinIc bool) ([]CASFileEntry, map[string]scannedFileMeta, error) {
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
	sources := map[string]scannedFileMeta{}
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
		digest, sz, err := hashFileStreaming(p)
		if err != nil {
			return nil, nil, err
		}
		sources[digest] = scannedFileMeta{path: p, size: sz}
		entries = append(entries, CASFileEntry{
			Path:       rel,
			BlobDigest: digest,
			SizeBytes:  sz,
			Executable: info.Mode().Perm()&0o111 != 0,
		})
	}
	return entries, sources, nil
}
