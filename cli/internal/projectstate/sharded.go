package projectstate

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/pool"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

const (
	KindShardedOutputArchive = "SHARDED_OUTPUT_ARCHIVE"
	shardManifestEntryName   = ".abr-shard-manifest.json"
	minFileLevelShardBytes   = 256 * 1024
)

// ShardManifest is embedded as .abr-shard-manifest.json inside every SHARDED_OUTPUT_ARCHIVE
// ZIP so restore can strictly validate every declared owned logical root before extracting.
type ShardManifest struct {
	SchemaVersion int      `json:"schemaVersion"`
	OwnedRoots    []string `json:"ownedRoots"`
	SplitRoot     bool     `json:"splitRoot,omitempty"`
}

func IsShardedArtifact(art model.StateArtifact) bool {
	return art.Kind == KindShardedOutputArchive
}

type shardFileEntry struct {
	ownedRoot  string
	absPath    string
	relPath    string
	size       int64
	isDir      bool
	isSymlink  bool
	linkTarget string
	mode       os.FileMode
	modTime    time.Time
}

// CaptureSharded packs non-history output roots into at most shardCount size-balanced
// compressed ZIP shards (SHARDED_OUTPUT_ARCHIVE), while keeping .gradle history roots
// as individual INCREMENTAL_HISTORY_ARCHIVE artifacts so outputs-only vs incremental-experimental
// policy checks stay strictly separated.
//
// When fewer output roots exist than shardCount (e.g. Xcode DerivedData, SwiftPM .build,
// Rust target/) or a single root dominates total size, CaptureSharded automatically uses
// file-level LPT bin-packing across all shardCount parallel shards so capture and restore
// scale across all CPU cores.
func (a *ArchiveProjectStateAdapter) CaptureSharded(req CaptureRequest, shardCount int) (CaptureReport, error) {
	if shardCount <= 0 {
		return a.Capture(req)
	}
	t0 := time.Now()
	wsAbs, err := filepath.Abs(req.WorkspaceDir)
	if err != nil {
		return CaptureReport{}, err
	}
	wsAbs = filepath.Clean(wsAbs)
	wsDigest := model.SHA256String(wsAbs)

	profile := req.Profile
	if profile == "" {
		profile = ProfileOutputsOnly
	}
	seen := map[string]bool{}
	sortedPaths := make([]string, 0, len(req.AllowedLogicalPaths))
	for _, p := range req.AllowedLogicalPaths {
		if !seen[p] {
			seen[p] = true
			sortedPaths = append(sortedPaths, p)
		}
	}
	sort.Strings(sortedPaths)

	rep := CaptureReport{
		Artifacts:    []model.StateArtifact{},
		SkippedPaths: map[string]string{},
	}

	type validRoot struct {
		logicalPath string
		targetPath  string
		isHist      bool
		excludeKt   bool
		estBytes    int64
	}
	var outputRoots, histRoots []validRoot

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
		vr := validRoot{
			logicalPath: logicalPath,
			targetPath:  targetPath,
			isHist:      isHist,
			excludeKt:   excludeKt,
		}
		if isHist {
			histRoots = append(histRoots, vr)
		} else {
			vr.estBytes = estimateDirBytes(targetPath)
			outputRoots = append(outputRoots, vr)
		}
	}

	// Decide whether to split output roots at file granularity for multi-core parallelism.
	var totalOutputBytes, maxRootBytes int64
	for _, r := range outputRoots {
		totalOutputBytes += r.estBytes
		if r.estBytes > maxRootBytes {
			maxRootBytes = r.estBytes
		}
	}
	useFileLevelSharding := false
	if len(outputRoots) > 0 && shardCount > 1 && totalOutputBytes >= minFileLevelShardBytes {
		avg := totalOutputBytes / int64(shardCount)
		if len(outputRoots) < shardCount || (avg > 0 && maxRootBytes > 2*avg) {
			useFileLevelSharding = true
		}
	}

	var rootShards [][]validRoot
	var fileShards [][]shardFileEntry

	if useFileLevelSharding {
		var allEntries []shardFileEntry
		for _, vr := range outputRoots {
			entries, err := collectRootEntries(wsAbs, vr.logicalPath, vr.targetPath, vr.excludeKt)
			if err != nil {
				return CaptureReport{}, err
			}
			allEntries = append(allEntries, entries...)
		}
		if len(allEntries) > 0 {
			k := shardCount
			if k > len(allEntries) {
				k = len(allEntries)
			}
			sort.Slice(allEntries, func(i, j int) bool {
				if allEntries[i].size == allEntries[j].size {
					return allEntries[i].relPath < allEntries[j].relPath
				}
				return allEntries[i].size > allEntries[j].size
			})
			fileShards = make([][]shardFileEntry, k)
			shardSizes := make([]int64, k)
			for _, e := range allEntries {
				minIdx := 0
				for i := 1; i < k; i++ {
					if shardSizes[i] < shardSizes[minIdx] {
						minIdx = i
					}
				}
				fileShards[minIdx] = append(fileShards[minIdx], e)
				weight := e.size
				if weight <= 0 {
					weight = 64
				}
				shardSizes[minIdx] += weight
			}
			for i := range fileShards {
				sort.Slice(fileShards[i], func(a, b int) bool {
					return fileShards[i][a].relPath < fileShards[i][b].relPath
				})
			}
		}
	} else if len(outputRoots) > 0 {
		// Greedy LPT bin-packing of outputRoots into K size-balanced shards.
		k := shardCount
		if k > len(outputRoots) {
			k = len(outputRoots)
		}
		bySize := append([]validRoot(nil), outputRoots...)
		sort.Slice(bySize, func(i, j int) bool {
			if bySize[i].estBytes == bySize[j].estBytes {
				return bySize[i].logicalPath < bySize[j].logicalPath
			}
			return bySize[i].estBytes > bySize[j].estBytes
		})
		rootShards = make([][]validRoot, k)
		shardSizes := make([]int64, k)
		for _, r := range bySize {
			minIdx := 0
			for i := 1; i < k; i++ {
				if shardSizes[i] < shardSizes[minIdx] {
					minIdx = i
				}
			}
			rootShards[minIdx] = append(rootShards[minIdx], r)
			shardSizes[minIdx] += r.estBytes
		}
		for i := range rootShards {
			sort.Slice(rootShards[i], func(a, b int) bool {
				return rootShards[i][a].logicalPath < rootShards[i][b].logicalPath
			})
		}
	}

	type captureItem struct {
		artifact     model.StateArtifact
		files        int
		uncompressed int64
		compressed   int64
	}

	preserveMtimes := shouldPreserveMtimes(req)
	compressionMode, _ := NormalizeCompressionMode(req.Compression)
	numOutputShards := len(rootShards)
	if useFileLevelSharding {
		numOutputShards = len(fileShards)
	}
	totalJobs := numOutputShards + len(histRoots)
	if totalJobs > 0 {
		results := make([]captureItem, totalJobs)
		err := pool.ForEachIndex(context.Background(), a.workerCount(totalJobs), totalJobs, func(_ context.Context, idx int) error {
			if idx < numOutputShards {
				var zipBytes []byte
				var files int
				var uncompressed int64
				var packErr error
				if useFileLevelSharding {
					zipBytes, files, uncompressed, packErr = packFileShardZip(fileShards[idx], preserveMtimes, compressionMode)
				} else {
					shardRoots := rootShards[idx]
					owned := make([]string, len(shardRoots))
					targets := make([]string, len(shardRoots))
					excludeKt := false
					for i, sr := range shardRoots {
						owned[i] = sr.logicalPath
						targets[i] = sr.targetPath
						excludeKt = excludeKt || sr.excludeKt
					}
					zipBytes, files, uncompressed, packErr = packShardedZip(wsAbs, owned, targets, excludeKt, preserveMtimes, compressionMode)
				}
				if packErr != nil {
					return packErr
				}
				ref, err := a.BlobStore.Put(zipBytes)
				if err != nil {
					return err
				}
				results[idx] = captureItem{
					artifact: model.StateArtifact{
						SchemaVersion: model.SchemaVersionV1,
						Kind:          KindShardedOutputArchive,
						Profile:       profile,
						LogicalPath:   fmt.Sprintf("abr-shards/shard-%03d", idx),
						BlobDigest:    ref.Digest,
						SizeBytes:     ref.SizeBytes,
						Compatibility: cloneCompat(req.Compatibility),
					},
					files:        files,
					uncompressed: uncompressed,
					compressed:   ref.SizeBytes,
				}
				return nil
			}
			hr := histRoots[idx-numOutputShards]
			zipBytes, files, uncompressed, err := packPathToZip(wsAbs, hr.logicalPath, hr.targetPath, true, false, preserveMtimes, compressionMode)
			if err != nil {
				return err
			}
			ref, err := a.BlobStore.Put(zipBytes)
			if err != nil {
				return err
			}
			compat := cloneCompat(req.Compatibility)
			compat.RequiresSameWorkspacePath = true
			compat.WorkspacePathDigest = model.StrPtr(wsDigest)
			results[idx] = captureItem{
				artifact: model.StateArtifact{
					SchemaVersion: model.SchemaVersionV1,
					Kind:          "INCREMENTAL_HISTORY_ARCHIVE",
					Profile:       profile,
					LogicalPath:   hr.logicalPath,
					BlobDigest:    ref.Digest,
					SizeBytes:     ref.SizeBytes,
					Compatibility: compat,
				},
				files:        files,
				uncompressed: uncompressed,
				compressed:   ref.SizeBytes,
			}
			return nil
		})
		if err != nil {
			return CaptureReport{}, err
		}
		for _, item := range results {
			rep.Artifacts = append(rep.Artifacts, item.artifact)
			rep.TotalFiles += item.files
			rep.TotalUncompressedBytes += item.uncompressed
			rep.TotalCompressedBytes += item.compressed
		}
	}

	rep.DurationMs = time.Since(t0).Milliseconds()
	return rep, nil
}

type pendingShardSymlink struct {
	dest   string
	target string
}

// RestoreSharded restores SHARDED_OUTPUT_ARCHIVE artifacts concurrently, validating every
// declared owned root and every archive entry before transactionally installing each root.
// Supports both exclusive-root shards and split-root file-level parallel shards atomically.
func (a *ArchiveProjectStateAdapter) RestoreSharded(req RestoreRequest) RestoreReport {
	t0 := time.Now()
	wsAbs, _ := filepath.Abs(req.WorkspaceDir)
	wsAbs = filepath.Clean(wsAbs)
	curWsDigest := model.SHA256String(wsAbs)

	rep := RestoreReport{
		RestoredArtifacts: []model.StateArtifact{},
		DeclinedReasons:   map[string]string{},
	}

	var valid []model.StateArtifact
	for _, art := range req.Artifacts {
		if reason := a.CheckCompatibility(art, req.CurrentCompatibility, curWsDigest, req.AllowExperimentalHistory); reason != "" {
			rep.DeclinedReasons[art.LogicalPath] = reason
			continue
		}
		valid = append(valid, art)
	}
	if len(valid) == 0 {
		rep.DurationMs = time.Since(t0).Milliseconds()
		return rep
	}

	type loadedShard struct {
		data         []byte
		cleanRoots   []string
		splitRoot    bool
		rejectReason string
	}
	loaded := make([]loadedShard, len(valid))

	// Phase 1: Download blobs & validate shard manifests concurrently.
	_ = pool.ForEachIndex(context.Background(), a.workerCount(len(valid)), len(valid), func(_ context.Context, idx int) error {
		art := valid[idx]
		data, err := a.BlobStore.Get(art.BlobDigest)
		if err != nil {
			if errors.Is(err, model.ErrCorruptedBlob) {
				loaded[idx].rejectReason = "CORRUPTED_BLOB: " + err.Error()
			} else {
				loaded[idx].rejectReason = "BLOB_READ_ERROR: " + err.Error()
			}
			return nil
		}
		if data == nil {
			loaded[idx].rejectReason = "BLOB_MISSING"
			return nil
		}
		cleanRoots, splitRoot, reason := parseAndValidateShardManifest(wsAbs, data)
		if reason != "" {
			loaded[idx].rejectReason = reason
			return nil
		}
		loaded[idx] = loadedShard{
			data:       data,
			cleanRoots: cleanRoots,
			splitRoot:  splitRoot,
		}
		return nil
	})

	// Detect which owned roots are shared across multiple shards (or explicitly marked SplitRoot).
	rootShardCount := map[string]int{}
	hasSplitShards := false
	for _, ls := range loaded {
		if ls.rejectReason != "" {
			continue
		}
		if ls.splitRoot {
			hasSplitShards = true
		}
		for _, r := range ls.cleanRoots {
			rootShardCount[r]++
			if rootShardCount[r] > 1 {
				hasSplitShards = true
			}
		}
	}

	type shardOutcome struct {
		files        int
		nbytes       int64
		symlinks     []pendingShardSymlink
		rejectReason string
	}
	outcomes := make([]shardOutcome, len(valid))

	if !hasSplitShards {
		// Fast path: every shard owns disjoint roots -> extract & install independently in parallel.
		_ = pool.ForEachIndex(context.Background(), a.workerCount(len(valid)), len(valid), func(_ context.Context, idx int) error {
			if loaded[idx].rejectReason != "" {
				outcomes[idx].rejectReason = loaded[idx].rejectReason
				return nil
			}
			files, nbytes, reason := a.extractAndInstallShardTransactionally(wsAbs, loaded[idx].data, loaded[idx].cleanRoots)
			outcomes[idx] = shardOutcome{files: files, nbytes: nbytes, rejectReason: reason}
			return nil
		})
	} else {
		// Shared-root parallel path: extract all shards concurrently into ONE shared staging dir,
		// materialize symlinks in Pass 2, then atomically install each root only if ALL its shards succeeded.
		sharedStaging, cleanupShared, err := workspaceTempDir(wsAbs, "abr-sharded-merge-*")
		if err != nil {
			for _, art := range valid {
				rep.DeclinedReasons[art.LogicalPath] = "STAGING_DIR_ERROR: " + err.Error()
			}
			rep.DurationMs = time.Since(t0).Milliseconds()
			return rep
		}
		defer cleanupShared()

		_ = pool.ForEachIndex(context.Background(), a.workerCount(len(valid)), len(valid), func(_ context.Context, idx int) error {
			if loaded[idx].rejectReason != "" {
				outcomes[idx].rejectReason = loaded[idx].rejectReason
				return nil
			}
			files, nbytes, symlinks, reason := a.extractShardIntoStaging(sharedStaging, loaded[idx].data, loaded[idx].cleanRoots)
			outcomes[idx] = shardOutcome{files: files, nbytes: nbytes, symlinks: symlinks, rejectReason: reason}
			return nil
		})

		// Determine if any shard failed (for any root); fail-closed on affected roots.
		allCleanRoots := map[string]bool{}
		for _, ls := range loaded {
			for _, r := range ls.cleanRoots {
				allCleanRoots[r] = true
			}
		}
		failedRoots := map[string]string{}
		for idx, ls := range loaded {
			if outcomes[idx].rejectReason != "" {
				if len(ls.cleanRoots) == 0 {
					// Corrupt/missing shard whose owned roots could not be read -> fail closed on all split roots.
					for r := range allCleanRoots {
						if _, exists := failedRoots[r]; !exists {
							failedRoots[r] = outcomes[idx].rejectReason
						}
					}
				} else {
					for _, r := range ls.cleanRoots {
						if _, exists := failedRoots[r]; !exists {
							failedRoots[r] = outcomes[idx].rejectReason
						}
					}
				}
			}
		}

		// Pass 2: Create all validated symlinks for surviving shards after all files are extracted.
		for idx, oc := range outcomes {
			if oc.rejectReason != "" {
				continue
			}
			for _, sl := range oc.symlinks {
				if err := os.MkdirAll(filepath.Dir(sl.dest), 0o755); err != nil {
					outcomes[idx].rejectReason = "MKDIR_FAILED: " + err.Error()
					for _, r := range loaded[idx].cleanRoots {
						failedRoots[r] = outcomes[idx].rejectReason
					}
					break
				}
				_ = os.Remove(sl.dest)
				if err := os.Symlink(filepath.FromSlash(sl.target), sl.dest); err != nil {
					outcomes[idx].rejectReason = "SYMLINK_CREATE_FAILED: " + err.Error()
					for _, r := range loaded[idx].cleanRoots {
						failedRoots[r] = outcomes[idx].rejectReason
					}
					break
				}
			}
		}

		// Pass 3: Atomically install each healthy root onto the workspace.
		sortedRoots := make([]string, 0, len(allCleanRoots))
		for r := range allCleanRoots {
			sortedRoots = append(sortedRoots, r)
		}
		sort.Strings(sortedRoots)
		for _, r := range sortedRoots {
			if _, bad := failedRoots[r]; bad {
				continue
			}
			ownedTarget := filepath.Clean(filepath.Join(wsAbs, filepath.FromSlash(r)))
			if reject := installStagedRootTransactionally(wsAbs, sharedStaging, r, ownedTarget); reject != "" {
				failedRoots[r] = reject
			}
		}

		// Propagate root install failures back to contributing shards.
		for idx, ls := range loaded {
			if outcomes[idx].rejectReason != "" {
				continue
			}
			for _, r := range ls.cleanRoots {
				if reason, bad := failedRoots[r]; bad {
					outcomes[idx].rejectReason = reason
					break
				}
			}
		}
	}

	for idx, art := range valid {
		oc := outcomes[idx]
		if oc.rejectReason != "" {
			rep.DeclinedReasons[art.LogicalPath] = oc.rejectReason
			continue
		}
		rep.RestoredArtifacts = append(rep.RestoredArtifacts, art)
		rep.RestoredFiles += oc.files
		rep.RestoredBytes += oc.nbytes
	}
	rep.DurationMs = time.Since(t0).Milliseconds()
	return rep
}

func parseAndValidateShardManifest(wsAbs string, zipBytes []byte) ([]string, bool, string) {
	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		return nil, false, "ARCHIVE_CORRUPT: " + err.Error()
	}
	var manifestBytes []byte
	for _, f := range zr.File {
		if f.Name == shardManifestEntryName {
			rc, err := f.Open()
			if err != nil {
				return nil, false, "SHARD_MANIFEST_UNREADABLE: " + err.Error()
			}
			manifestBytes, err = io.ReadAll(io.LimitReader(rc, 4*1024*1024))
			_ = rc.Close()
			if err != nil {
				return nil, false, "SHARD_MANIFEST_UNREADABLE: " + err.Error()
			}
			break
		}
	}
	if len(manifestBytes) == 0 {
		return nil, false, "SHARD_MANIFEST_MISSING"
	}
	manifest, err := model.DecodeVersioned[ShardManifest](manifestBytes, model.SchemaVersionV1)
	if err != nil || len(manifest.OwnedRoots) == 0 {
		return nil, false, "SHARD_MANIFEST_INVALID"
	}

	cleanRoots := make([]string, 0, len(manifest.OwnedRoots))
	for _, r := range manifest.OwnedRoots {
		lp, err := requireValidLogicalPath(r)
		if err != nil {
			return nil, false, "INVALID_LOGICAL_PATH: " + r
		}
		if isProtectedSourceRoot(lp) || isForbiddenRoot(lp, ProfileOutputsOnly) {
			return nil, false, "FORBIDDEN_SHARD_ROOT: " + lp
		}
		target := filepath.Clean(filepath.Join(wsAbs, filepath.FromSlash(lp)))
		if !isSubPath(wsAbs, target) {
			return nil, false, "OWNED_ROOT_ESCAPES_WORKSPACE: " + lp
		}
		cleanRoots = append(cleanRoots, lp)
	}
	return cleanRoots, manifest.SplitRoot, ""
}

func (a *ArchiveProjectStateAdapter) extractShardIntoStaging(stagingRoot string, zipBytes []byte, cleanRoots []string) (int, int64, []pendingShardSymlink, string) {
	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		return 0, 0, nil, "ARCHIVE_CORRUPT: " + err.Error()
	}

	maxEntries := a.Limits.MaxEntriesPerArtifact * len(cleanRoots)
	if maxEntries <= 0 || maxEntries > 2_000_000 {
		maxEntries = 2_000_000
	}
	if len(zr.File) > maxEntries {
		return 0, 0, nil, "ARCHIVE_ENTRY_LIMIT_EXCEEDED"
	}
	maxBytes := a.Limits.MaxUncompressedBytesPerArtifact * int64(len(cleanRoots))
	if maxBytes <= 0 || maxBytes > 8*1024*1024*1024 {
		maxBytes = 8 * 1024 * 1024 * 1024
	}

	findOwningRoot := func(cleanName string) string {
		for _, r := range cleanRoots {
			if cleanName == r || strings.HasPrefix(cleanName, r+"/") {
				return r
			}
		}
		return ""
	}

	var symlinks []pendingShardSymlink
	var fileCount int
	var totalUncompressed int64
	createdDirs := make(map[string]bool, 64)
	copyBuf := make([]byte, 128*1024)
	for _, f := range zr.File {
		if f.Name == shardManifestEntryName {
			continue
		}
		rawName := f.Name
		if strings.HasPrefix(rawName, "/") || strings.Contains(rawName, "\\") || strings.ContainsRune(rawName, 0) {
			return 0, 0, nil, "UNSAFE_ARCHIVE_PATH: " + rawName
		}
		cleanName := strings.TrimSuffix(rawName, "/")
		if cleanName == "" {
			continue
		}
		if _, err := requireValidLogicalPath(cleanName); err != nil {
			return 0, 0, nil, "PATH_TRAVERSAL: " + rawName
		}
		if isProtectedSourceRoot(cleanName) {
			return 0, 0, nil, "PROTECTED_SOURCE_COLLISION: " + cleanName
		}
		owningRoot := findOwningRoot(cleanName)
		if owningRoot == "" {
			return 0, 0, nil, "OUTSIDE_OWNED_ROOT: " + cleanName
		}
		stagedDest := filepath.Clean(filepath.Join(stagingRoot, filepath.FromSlash(cleanName)))
		if !isSubPath(stagingRoot, stagedDest) {
			return 0, 0, nil, "STAGING_ESCAPE: " + rawName
		}
		if f.Mode()&os.ModeSymlink != 0 {
			rc, err := f.Open()
			if err != nil {
				return 0, 0, nil, "ARCHIVE_CORRUPT: " + err.Error()
			}
			tb, readErr := io.ReadAll(io.LimitReader(rc, 4096))
			_ = rc.Close()
			if readErr != nil {
				return 0, 0, nil, "ARCHIVE_CORRUPT: " + readErr.Error()
			}
			target := string(tb)
			if reason := ValidateSafeRelativeSymlink(owningRoot, cleanName, target); reason != "" {
				return 0, 0, nil, reason + ": " + cleanName + " -> " + target
			}
			symlinks = append(symlinks, pendingShardSymlink{dest: stagedDest, target: target})
			fileCount++
			continue
		}
		if f.FileInfo().IsDir() || strings.HasSuffix(rawName, "/") {
			if !createdDirs[stagedDest] {
				if err := os.MkdirAll(stagedDest, 0o755); err != nil {
					return 0, 0, nil, "MKDIR_FAILED: " + err.Error()
				}
				createdDirs[stagedDest] = true
			}
			continue
		}
		parentDir := filepath.Dir(stagedDest)
		if !createdDirs[parentDir] {
			if err := os.MkdirAll(parentDir, 0o755); err != nil {
				return 0, 0, nil, "MKDIR_FAILED: " + err.Error()
			}
			createdDirs[parentDir] = true
		}
		rc, err := f.Open()
		if err != nil {
			return 0, 0, nil, "ARCHIVE_CORRUPT: " + err.Error()
		}
		perm := os.FileMode(0o644)
		if f.Mode()&0o111 != 0 {
			perm = 0o755
		}
		outFile, err := os.OpenFile(stagedDest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
		if err != nil {
			_ = rc.Close()
			return 0, 0, nil, "WRITE_FAILED: " + err.Error()
		}
		limited := io.LimitReader(rc, maxBytes-totalUncompressed+1)
		n, copyErr := io.CopyBuffer(outFile, limited, copyBuf)
		closeErr := outFile.Close()
		_ = rc.Close()
		if copyErr != nil {
			return 0, 0, nil, "ARCHIVE_CORRUPT: " + copyErr.Error()
		}
		if closeErr != nil {
			return 0, 0, nil, "WRITE_FAILED: " + closeErr.Error()
		}
		if !f.Modified.IsZero() && f.Modified.Year() > 1980 {
			_ = os.Chtimes(stagedDest, f.Modified, f.Modified)
		}
		totalUncompressed += n
		if totalUncompressed > maxBytes {
			return 0, 0, nil, "SIZE_BOMB_LIMIT_EXCEEDED"
		}
		fileCount++
	}
	return fileCount, totalUncompressed, symlinks, ""
}

func (a *ArchiveProjectStateAdapter) extractAndInstallShardTransactionally(wsAbs string, zipBytes []byte, cleanRoots []string) (int, int64, string) {
	stagingRoot, cleanupStaging, err := workspaceTempDir(wsAbs, "abr-shard-restore-*")
	if err != nil {
		return 0, 0, "STAGING_DIR_ERROR: " + err.Error()
	}
	defer cleanupStaging()

	fileCount, totalUncompressed, symlinks, reject := a.extractShardIntoStaging(stagingRoot, zipBytes, cleanRoots)
	if reject != "" {
		return 0, 0, reject
	}
	for _, sl := range symlinks {
		if err := os.MkdirAll(filepath.Dir(sl.dest), 0o755); err != nil {
			return 0, 0, "MKDIR_FAILED: " + err.Error()
		}
		_ = os.Remove(sl.dest)
		if err := os.Symlink(filepath.FromSlash(sl.target), sl.dest); err != nil {
			return 0, 0, "SYMLINK_CREATE_FAILED: " + err.Error()
		}
	}

	// Transactionally install each declared root onto the workspace filesystem (O(1) rename).
	for _, r := range cleanRoots {
		ownedTarget := filepath.Clean(filepath.Join(wsAbs, filepath.FromSlash(r)))
		if reject := installStagedRootTransactionally(wsAbs, stagingRoot, r, ownedTarget); reject != "" {
			return 0, 0, reject
		}
	}
	return fileCount, totalUncompressed, ""
}

func registerFastDeflate(zw *zip.Writer) {
	zw.RegisterCompressor(zip.Deflate, func(out io.Writer) (io.WriteCloser, error) {
		return flate.NewWriter(out, flate.BestSpeed)
	})
}

func collectRootEntries(wsAbs, ownedRoot, targetPath string, excludeKotlinIc bool) ([]shardFileEntry, error) {
	var paths []string
	err := filepath.WalkDir(targetPath, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		paths = append(paths, p)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(paths)

	entries := make([]shardFileEntry, 0, len(paths))
	for _, p := range paths {
		rel, err := filepath.Rel(wsAbs, p)
		if err != nil {
			return nil, err
		}
		rel = filepath.ToSlash(rel)
		if isExcludedFile(rel, false, excludeKotlinIc) {
			continue
		}
		info, err := os.Lstat(p)
		if err != nil {
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			linkTarget, lerr := os.Readlink(p)
			linkTarget = filepath.ToSlash(linkTarget)
			if lerr != nil || ValidateSafeRelativeSymlink(ownedRoot, rel, linkTarget) != "" {
				continue
			}
			entries = append(entries, shardFileEntry{
				ownedRoot:  ownedRoot,
				absPath:    p,
				relPath:    rel,
				isSymlink:  true,
				linkTarget: linkTarget,
				mode:       info.Mode(),
				modTime:    info.ModTime().UTC(),
			})
		} else if info.IsDir() {
			entries = append(entries, shardFileEntry{
				ownedRoot: ownedRoot,
				absPath:   p,
				relPath:   rel,
				isDir:     true,
				mode:      info.Mode(),
				modTime:   info.ModTime().UTC(),
			})
		} else if info.Mode().IsRegular() {
			entries = append(entries, shardFileEntry{
				ownedRoot: ownedRoot,
				absPath:   p,
				relPath:   rel,
				size:      info.Size(),
				mode:      info.Mode(),
				modTime:   info.ModTime().UTC(),
			})
		}
	}
	return entries, nil
}

func packFileShardZip(entries []shardFileEntry, preserveMtimes bool, compressionMode string) ([]byte, int, int64, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	registerFastDeflate(zw)
	copyBuf := make([]byte, 128*1024)

	rootSet := map[string]bool{}
	for _, e := range entries {
		rootSet[e.ownedRoot] = true
	}
	ownedRoots := make([]string, 0, len(rootSet))
	for r := range rootSet {
		ownedRoots = append(ownedRoots, r)
	}
	sort.Strings(ownedRoots)

	manifestBytes, err := model.CanonicalMarshal(ShardManifest{
		SchemaVersion: model.SchemaVersionV1,
		OwnedRoots:    ownedRoots,
		SplitRoot:     true,
	})
	if err != nil {
		return nil, 0, 0, err
	}
	mhdr := &zip.FileHeader{Name: shardManifestEntryName, Method: zip.Deflate}
	mhdr.Modified = time.Unix(0, 0).UTC()
	mw, err := zw.CreateHeader(mhdr)
	if err != nil {
		return nil, 0, 0, err
	}
	if _, err := mw.Write(manifestBytes); err != nil {
		return nil, 0, 0, err
	}

	var files int
	var uncompressed int64
	for _, e := range entries {
		modTime := time.Unix(0, 0).UTC()
		if preserveMtimes {
			modTime = e.modTime
		}
		if e.isSymlink {
			hdr := &zip.FileHeader{Name: e.relPath, Method: zip.Deflate}
			hdr.SetMode(os.ModeSymlink | 0o777)
			hdr.Modified = modTime
			w, err := zw.CreateHeader(hdr)
			if err != nil {
				return nil, 0, 0, err
			}
			if _, err := w.Write([]byte(e.linkTarget)); err != nil {
				return nil, 0, 0, err
			}
			files++
		} else if e.isDir {
			hdr := &zip.FileHeader{Name: e.relPath + "/", Method: zip.Deflate}
			hdr.Modified = modTime
			if _, err := zw.CreateHeader(hdr); err != nil {
				return nil, 0, 0, err
			}
		} else {
			hdr := &zip.FileHeader{Name: e.relPath, Method: zipMethodForFile(e.relPath, compressionMode)}
			hdr.Modified = modTime
			if e.mode.Perm()&0o111 != 0 {
				hdr.SetMode(0o755)
			}
			w, err := zw.CreateHeader(hdr)
			if err != nil {
				return nil, 0, 0, err
			}
			f, err := os.Open(e.absPath)
			if err != nil {
				return nil, 0, 0, err
			}
			n, copyErr := io.CopyBuffer(w, f, copyBuf)
			_ = f.Close()
			if copyErr != nil {
				return nil, 0, 0, copyErr
			}
			files++
			uncompressed += n
		}
	}
	if err := zw.Close(); err != nil {
		return nil, 0, 0, err
	}
	return buf.Bytes(), files, uncompressed, nil
}

func packShardedZip(wsAbs string, ownedRoots, targetPaths []string, excludeKotlinIc, preserveMtimes bool, compressionMode string) ([]byte, int, int64, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	registerFastDeflate(zw)
	copyBuf := make([]byte, 128*1024)

	manifestBytes, err := model.CanonicalMarshal(ShardManifest{
		SchemaVersion: model.SchemaVersionV1,
		OwnedRoots:    ownedRoots,
	})
	if err != nil {
		return nil, 0, 0, err
	}
	mhdr := &zip.FileHeader{Name: shardManifestEntryName, Method: zip.Deflate}
	mhdr.Modified = time.Unix(0, 0).UTC()
	mw, err := zw.CreateHeader(mhdr)
	if err != nil {
		return nil, 0, 0, err
	}
	if _, err := mw.Write(manifestBytes); err != nil {
		return nil, 0, 0, err
	}

	var files int
	var uncompressed int64
	for rootIdx, targetPath := range targetPaths {
		entries, err := collectRootEntries(wsAbs, ownedRoots[rootIdx], targetPath, excludeKotlinIc)
		if err != nil {
			return nil, 0, 0, err
		}
		for _, e := range entries {
			modTime := time.Unix(0, 0).UTC()
			if preserveMtimes {
				modTime = e.modTime
			}
			if e.isSymlink {
				hdr := &zip.FileHeader{Name: e.relPath, Method: zip.Deflate}
				hdr.SetMode(os.ModeSymlink | 0o777)
				hdr.Modified = modTime
				w, err := zw.CreateHeader(hdr)
				if err != nil {
					return nil, 0, 0, err
				}
				if _, err := w.Write([]byte(e.linkTarget)); err != nil {
					return nil, 0, 0, err
				}
				files++
			} else if e.isDir {
				hdr := &zip.FileHeader{Name: e.relPath + "/", Method: zip.Deflate}
				hdr.Modified = modTime
				if _, err := zw.CreateHeader(hdr); err != nil {
					return nil, 0, 0, err
				}
			} else {
				hdr := &zip.FileHeader{Name: e.relPath, Method: zipMethodForFile(e.relPath, compressionMode)}
				hdr.Modified = modTime
				if e.mode.Perm()&0o111 != 0 {
					hdr.SetMode(0o755)
				}
				w, err := zw.CreateHeader(hdr)
				if err != nil {
					return nil, 0, 0, err
				}
				f, err := os.Open(e.absPath)
				if err != nil {
					return nil, 0, 0, err
				}
				n, copyErr := io.CopyBuffer(w, f, copyBuf)
				_ = f.Close()
				if copyErr != nil {
					return nil, 0, 0, copyErr
				}
				files++
				uncompressed += n
			}
		}
	}
	if err := zw.Close(); err != nil {
		return nil, 0, 0, err
	}
	return buf.Bytes(), files, uncompressed, nil
}

func estimateDirBytes(root string) int64 {
	var total int64
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, ierr := d.Info(); ierr == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}

func cloneCompat(src model.CompatibilityRequirements) model.CompatibilityRequirements {
	c := src
	c.PluginVersions = make(map[string]string, len(src.PluginVersions))
	for k, v := range src.PluginVersions {
		c.PluginVersions[k] = v
	}
	return c
}

// Helper ensuring RestoreSharded uses a store.BlobStore cleanly.
var _ store.BlobStore = (*store.LocalFileStore)(nil)
