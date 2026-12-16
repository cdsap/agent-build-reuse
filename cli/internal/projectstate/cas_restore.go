package projectstate

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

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
		logicalPath, err := requireValidLogicalPath(art.LogicalPath)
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
			if entry.SymlinkTarget != "" {
				continue
			}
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
			if entry.SymlinkTarget != "" {
				continue
			}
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

func validateManifestPaths(ownedLogicalRoot string, manifest CASFileManifest, limits RestoreLimits) string {
	if len(manifest.Files) > limits.MaxEntriesPerArtifact {
		return "ARCHIVE_ENTRY_LIMIT_EXCEEDED"
	}
	for _, entry := range manifest.Files {
		if _, err := requireValidLogicalPath(entry.Path); err != nil {
			return "PATH_TRAVERSAL: " + entry.Path
		}
		if isProtectedSourceRoot(entry.Path) {
			return "PROTECTED_SOURCE_COLLISION: " + entry.Path
		}
		if entry.Path != ownedLogicalRoot && !strings.HasPrefix(entry.Path, ownedLogicalRoot+"/") {
			return fmt.Sprintf("OUTSIDE_OWNED_ROOT: %s not under %s", entry.Path, ownedLogicalRoot)
		}
		if entry.SymlinkTarget != "" {
			if reason := ValidateSafeRelativeSymlink(ownedLogicalRoot, entry.Path, entry.SymlinkTarget); reason != "" {
				return reason + ": " + entry.Path + " -> " + entry.SymlinkTarget
			}
		}
	}
	return ""
}

// restoreBlobPool bounds in-memory CAS blob caching to maxMemBytes, transparently
// spilling overflow blobs to workspace-local temporary files and evicting entries
// once all referencing manifests have consumed them.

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
	var symlinks []CASFileEntry
	for _, entry := range manifest.Files {
		if entry.SymlinkTarget != "" {
			symlinks = append(symlinks, entry)
			continue
		}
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
		if entry.ModTimeUnixNano > 0 {
			ts := time.Unix(0, entry.ModTimeUnixNano).UTC()
			_ = os.Chtimes(dest, ts, ts)
		}
		totalBytes += n
		if totalBytes > a.Limits.MaxUncompressedBytesPerArtifact {
			return 0, 0, "SIZE_BOMB_LIMIT_EXCEEDED"
		}
	}
	// Pass 2: create validated relative symlinks AFTER regular files.
	for _, entry := range symlinks {
		dest := filepath.Clean(filepath.Join(stagingRoot, filepath.FromSlash(entry.Path)))
		if !isSubPath(stagingRoot, dest) {
			return 0, 0, "STAGING_ESCAPE: " + entry.Path
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return 0, 0, "MKDIR_FAILED: " + err.Error()
		}
		_ = os.Remove(dest)
		if err := os.Symlink(filepath.FromSlash(entry.SymlinkTarget), dest); err != nil {
			return 0, 0, "SYMLINK_CREATE_FAILED: " + err.Error()
		}
	}

	if reject := installStagedRootTransactionally(wsAbs, stagingRoot, ownedLogicalRoot, ownedTarget); reject != "" {
		return 0, 0, reject
	}
	return len(manifest.Files), totalBytes, ""
}
