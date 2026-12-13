package projectstate

import (
	"errors"
	"fmt"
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

	var roots []scannedRoot
	blobPayloads := map[string][]byte{}

	if len(validRoots) > 0 {
		type scanOutcome struct {
			entries  []CASFileEntry
			payloads map[string][]byte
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
					entries, payloads, err := scanCASRoot(wsAbs, vr.targetPath, vr.isHist, vr.excludeKt)
					if err != nil {
						errMu.Lock()
						if firstErr == nil {
							firstErr = err
						}
						errMu.Unlock()
						return
					}
					outcomes[idx] = scanOutcome{entries: entries, payloads: payloads}
				}
			}()
		}
		wg.Wait()
		if firstErr != nil {
			return CASCaptureReport{}, firstErr
		}
		for idx, vr := range validRoots {
			oc := outcomes[idx]
			for d, data := range oc.payloads {
				blobPayloads[d] = data
			}
			roots = append(roots, scannedRoot{
				logicalPath: vr.logicalPath,
				isHist:      vr.isHist,
				entries:     oc.entries,
			})
		}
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

	// Stage 2: Concurrently pre-fetch ALL unique file blobs across ALL decoded manifests in one pool.
	blobCache := make(map[string][]byte, len(uniqueFileDigests))
	blobErrs := make(map[string]error)
	if len(uniqueFileDigests) > 0 {
		workers := a.workerCount(len(uniqueFileDigests))
		jobCh := make(chan string, len(uniqueFileDigests))
		for _, d := range uniqueFileDigests {
			jobCh <- d
		}
		close(jobCh)
		var (
			wg sync.WaitGroup
			mu sync.Mutex
		)
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for d := range jobCh {
					data, err := a.BlobStore.Get(d)
					mu.Lock()
					if err != nil {
						blobErrs[d] = err
					} else if data != nil {
						blobCache[d] = data
					}
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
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
			files, nbytes, rejectReason := a.restoreManifestTransactionally(wsAbs, da.logicalPath, da.manifest, blobCache, blobErrs)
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

func (a *ContentAddressedAdapter) restoreManifestTransactionally(wsAbs, ownedLogicalRoot string, manifest CASFileManifest, blobCache map[string][]byte, blobErrs map[string]error) (int, int64, string) {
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
		if err, hasErr := blobErrs[entry.BlobDigest]; hasErr {
			if errors.Is(err, model.ErrCorruptedBlob) {
				return 0, 0, "CORRUPTED_BLOB: " + err.Error()
			}
			return 0, 0, "BLOB_READ_ERROR: " + err.Error()
		}
		data, ok := blobCache[entry.BlobDigest]
		if !ok {
			return 0, 0, "BLOB_MISSING: " + entry.BlobDigest
		}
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

	if reject := installStagedRootTransactionally(wsAbs, stagingRoot, ownedLogicalRoot, ownedTarget); reject != "" {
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
