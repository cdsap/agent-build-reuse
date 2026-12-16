package projectstate

import (
	"archive/zip"
	"bytes"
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
)

// ShardManifest is embedded as .abr-shard-manifest.json inside every SHARDED_OUTPUT_ARCHIVE
// ZIP so restore can strictly validate every declared owned logical root before extracting.
type ShardManifest struct {
	SchemaVersion int      `json:"schemaVersion"`
	OwnedRoots    []string `json:"ownedRoots"`
}

func IsShardedArtifact(art model.StateArtifact) bool {
	return art.Kind == KindShardedOutputArchive
}

// CaptureSharded packs non-history output roots into at most shardCount size-balanced
// compressed ZIP shards (SHARDED_OUTPUT_ARCHIVE), while keeping .gradle history roots
// as individual INCREMENTAL_HISTORY_ARCHIVE artifacts so outputs-only vs incremental-experimental
// policy checks stay strictly separated.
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

	// Greedy LPT bin-packing of outputRoots into K size-balanced shards.
	var shards [][]validRoot
	if len(outputRoots) > 0 {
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
		shards = make([][]validRoot, k)
		shardSizes := make([]int64, k)
		for _, r := range bySize {
			minIdx := 0
			for i := 1; i < k; i++ {
				if shardSizes[i] < shardSizes[minIdx] {
					minIdx = i
				}
			}
			shards[minIdx] = append(shards[minIdx], r)
			shardSizes[minIdx] += r.estBytes
		}
		for i := range shards {
			sort.Slice(shards[i], func(a, b int) bool {
				return shards[i][a].logicalPath < shards[i][b].logicalPath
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
	totalJobs := len(shards) + len(histRoots)
	if totalJobs > 0 {
		results := make([]captureItem, totalJobs)
		err := pool.ForEachIndex(context.Background(), a.workerCount(totalJobs), totalJobs, func(_ context.Context, idx int) error {
			if idx < len(shards) {
				shardRoots := shards[idx]
				owned := make([]string, len(shardRoots))
				targets := make([]string, len(shardRoots))
				excludeKt := false
				for i, sr := range shardRoots {
					owned[i] = sr.logicalPath
					targets[i] = sr.targetPath
					excludeKt = excludeKt || sr.excludeKt
				}
				zipBytes, files, uncompressed, err := packShardedZip(wsAbs, owned, targets, excludeKt, preserveMtimes)
				if err != nil {
					return err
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
			hr := histRoots[idx-len(shards)]
			zipBytes, files, uncompressed, err := packPathToZip(wsAbs, hr.logicalPath, hr.targetPath, true, false, preserveMtimes)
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

// RestoreSharded restores SHARDED_OUTPUT_ARCHIVE artifacts concurrently, validating every
// declared owned root and every archive entry before transactionally installing each root.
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

	type shardOutcome struct {
		files        int
		nbytes       int64
		rejectReason string
	}
	outcomes := make([]shardOutcome, len(valid))
	if len(valid) > 0 {
		_ = pool.ForEachIndex(context.Background(), a.workerCount(len(valid)), len(valid), func(_ context.Context, idx int) error {
			art := valid[idx]
			data, err := a.BlobStore.Get(art.BlobDigest)
			if err != nil {
				if errors.Is(err, model.ErrCorruptedBlob) {
					outcomes[idx] = shardOutcome{rejectReason: "CORRUPTED_BLOB: " + err.Error()}
				} else {
					outcomes[idx] = shardOutcome{rejectReason: "BLOB_READ_ERROR: " + err.Error()}
				}
				return nil
			}
			if data == nil {
				outcomes[idx] = shardOutcome{rejectReason: "BLOB_MISSING"}
				return nil
			}
			files, nbytes, reason := a.extractAndInstallShardTransactionally(wsAbs, data)
			outcomes[idx] = shardOutcome{files: files, nbytes: nbytes, rejectReason: reason}
			return nil
		})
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

func (a *ArchiveProjectStateAdapter) extractAndInstallShardTransactionally(wsAbs string, zipBytes []byte) (int, int64, string) {
	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		return 0, 0, "ARCHIVE_CORRUPT: " + err.Error()
	}

	// 1. Locate and decode .abr-shard-manifest.json
	var manifestBytes []byte
	for _, f := range zr.File {
		if f.Name == shardManifestEntryName {
			rc, err := f.Open()
			if err != nil {
				return 0, 0, "SHARD_MANIFEST_UNREADABLE: " + err.Error()
			}
			manifestBytes, err = io.ReadAll(io.LimitReader(rc, 4*1024*1024))
			_ = rc.Close()
			if err != nil {
				return 0, 0, "SHARD_MANIFEST_UNREADABLE: " + err.Error()
			}
			break
		}
	}
	if len(manifestBytes) == 0 {
		return 0, 0, "SHARD_MANIFEST_MISSING"
	}
	manifest, err := model.DecodeVersioned[ShardManifest](manifestBytes, model.SchemaVersionV1)
	if err != nil || len(manifest.OwnedRoots) == 0 {
		return 0, 0, "SHARD_MANIFEST_INVALID"
	}

	// 2. Validate every declared owned root before extracting a single file.
	cleanRoots := make([]string, 0, len(manifest.OwnedRoots))
	for _, r := range manifest.OwnedRoots {
		lp, err := model.RequireValidLogicalPath(r)
		if err != nil {
			return 0, 0, "INVALID_LOGICAL_PATH: " + r
		}
		if isProtectedSourceRoot(lp) || isForbiddenRoot(lp, ProfileOutputsOnly) {
			return 0, 0, "FORBIDDEN_SHARD_ROOT: " + lp
		}
		target := filepath.Clean(filepath.Join(wsAbs, filepath.FromSlash(lp)))
		if !isSubPath(wsAbs, target) {
			return 0, 0, "OWNED_ROOT_ESCAPES_WORKSPACE: " + lp
		}
		cleanRoots = append(cleanRoots, lp)
	}

	maxEntries := a.Limits.MaxEntriesPerArtifact * len(cleanRoots)
	if maxEntries <= 0 || maxEntries > 2_000_000 {
		maxEntries = 2_000_000
	}
	if len(zr.File) > maxEntries {
		return 0, 0, "ARCHIVE_ENTRY_LIMIT_EXCEEDED"
	}
	maxBytes := a.Limits.MaxUncompressedBytesPerArtifact * int64(len(cleanRoots))
	if maxBytes <= 0 || maxBytes > 8*1024*1024*1024 {
		maxBytes = 8 * 1024 * 1024 * 1024
	}

	stagingRoot, cleanupStaging, err := workspaceTempDir(wsAbs, "abr-shard-restore-*")
	if err != nil {
		return 0, 0, "STAGING_DIR_ERROR: " + err.Error()
	}
	defer cleanupStaging()

	findOwningRoot := func(cleanName string) string {
		for _, r := range cleanRoots {
			if cleanName == r || strings.HasPrefix(cleanName, r+"/") {
				return r
			}
		}
		return ""
	}

	type pendingShardSymlink struct {
		dest   string
		target string
	}
	var symlinks []pendingShardSymlink
	var fileCount int
	var totalUncompressed int64
	for _, f := range zr.File {
		if f.Name == shardManifestEntryName {
			continue
		}
		rawName := f.Name
		if strings.HasPrefix(rawName, "/") || strings.Contains(rawName, "\\") || strings.ContainsRune(rawName, 0) {
			return 0, 0, "UNSAFE_ARCHIVE_PATH: " + rawName
		}
		cleanName := strings.TrimSuffix(rawName, "/")
		if cleanName == "" {
			continue
		}
		if _, err := model.RequireValidLogicalPath(cleanName); err != nil {
			return 0, 0, "PATH_TRAVERSAL: " + rawName
		}
		if isProtectedSourceRoot(cleanName) {
			return 0, 0, "PROTECTED_SOURCE_COLLISION: " + cleanName
		}
		owningRoot := findOwningRoot(cleanName)
		if owningRoot == "" {
			return 0, 0, "OUTSIDE_OWNED_ROOT: " + cleanName
		}
		stagedDest := filepath.Clean(filepath.Join(stagingRoot, filepath.FromSlash(cleanName)))
		if !isSubPath(stagingRoot, stagedDest) {
			return 0, 0, "STAGING_ESCAPE: " + rawName
		}
		if f.Mode()&os.ModeSymlink != 0 {
			rc, err := f.Open()
			if err != nil {
				return 0, 0, "ARCHIVE_CORRUPT: " + err.Error()
			}
			tb, readErr := io.ReadAll(io.LimitReader(rc, 4096))
			_ = rc.Close()
			if readErr != nil {
				return 0, 0, "ARCHIVE_CORRUPT: " + readErr.Error()
			}
			target := string(tb)
			if reason := ValidateSafeRelativeSymlink(owningRoot, cleanName, target); reason != "" {
				return 0, 0, reason + ": " + cleanName + " -> " + target
			}
			symlinks = append(symlinks, pendingShardSymlink{dest: stagedDest, target: target})
			fileCount++
			continue
		}
		if f.FileInfo().IsDir() || strings.HasSuffix(rawName, "/") {
			if err := os.MkdirAll(stagedDest, 0o755); err != nil {
				return 0, 0, "MKDIR_FAILED: " + err.Error()
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(stagedDest), 0o755); err != nil {
			return 0, 0, "MKDIR_FAILED: " + err.Error()
		}
		rc, err := f.Open()
		if err != nil {
			return 0, 0, "ARCHIVE_CORRUPT: " + err.Error()
		}
		outFile, err := os.Create(stagedDest)
		if err != nil {
			_ = rc.Close()
			return 0, 0, "WRITE_FAILED: " + err.Error()
		}
		limited := io.LimitReader(rc, maxBytes-totalUncompressed+1)
		n, copyErr := io.Copy(outFile, limited)
		closeErr := outFile.Close()
		_ = rc.Close()
		if copyErr != nil {
			return 0, 0, "ARCHIVE_CORRUPT: " + copyErr.Error()
		}
		if closeErr != nil {
			return 0, 0, "WRITE_FAILED: " + closeErr.Error()
		}
		if f.Mode()&0o111 != 0 {
			_ = os.Chmod(stagedDest, 0o755)
		}
		if !f.Modified.IsZero() && f.Modified.Year() > 1980 {
			_ = os.Chtimes(stagedDest, f.Modified, f.Modified)
		}
		totalUncompressed += n
		if totalUncompressed > maxBytes {
			return 0, 0, "SIZE_BOMB_LIMIT_EXCEEDED"
		}
		fileCount++
	}
	for _, sl := range symlinks {
		if err := os.MkdirAll(filepath.Dir(sl.dest), 0o755); err != nil {
			return 0, 0, "MKDIR_FAILED: " + err.Error()
		}
		_ = os.Remove(sl.dest)
		if err := os.Symlink(sl.target, sl.dest); err != nil {
			return 0, 0, "SYMLINK_CREATE_FAILED: " + err.Error()
		}
	}

	// 3. Transactionally install each declared root onto the workspace filesystem (O(1) rename).
	for _, r := range cleanRoots {
		ownedTarget := filepath.Clean(filepath.Join(wsAbs, filepath.FromSlash(r)))
		if reject := installStagedRootTransactionally(wsAbs, stagingRoot, r, ownedTarget); reject != "" {
			return 0, 0, reject
		}
	}
	return fileCount, totalUncompressed, ""
}

func packShardedZip(wsAbs string, ownedRoots, targetPaths []string, excludeKotlinIc, preserveMtimes bool) ([]byte, int, int64, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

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
		ownedRoot := ownedRoots[rootIdx]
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
			return nil, 0, 0, err
		}
		sort.Strings(paths)

		for _, p := range paths {
			rel, err := filepath.Rel(wsAbs, p)
			if err != nil {
				return nil, 0, 0, err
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
				if lerr != nil || ValidateSafeRelativeSymlink(ownedRoot, rel, linkTarget) != "" {
					continue
				}
				hdr := &zip.FileHeader{Name: rel, Method: zip.Deflate}
				hdr.SetMode(os.ModeSymlink | 0o777)
				if preserveMtimes {
					hdr.Modified = info.ModTime().UTC()
				} else {
					hdr.Modified = time.Unix(0, 0).UTC()
				}
				w, err := zw.CreateHeader(hdr)
				if err != nil {
					return nil, 0, 0, err
				}
				if _, err := w.Write([]byte(linkTarget)); err != nil {
					return nil, 0, 0, err
				}
				files++
				continue
			}
			if info.IsDir() {
				hdr := &zip.FileHeader{Name: rel + "/", Method: zip.Deflate}
				if preserveMtimes {
					hdr.Modified = info.ModTime().UTC()
				} else {
					hdr.Modified = time.Unix(0, 0).UTC()
				}
				if _, err := zw.CreateHeader(hdr); err != nil {
					return nil, 0, 0, err
				}
			} else if info.Mode().IsRegular() {
				hdr := &zip.FileHeader{Name: rel, Method: zip.Deflate}
				if preserveMtimes {
					hdr.Modified = info.ModTime().UTC()
				} else {
					hdr.Modified = time.Unix(0, 0).UTC()
				}
				if info.Mode().Perm()&0o111 != 0 {
					hdr.SetMode(0o755)
				}
				w, err := zw.CreateHeader(hdr)
				if err != nil {
					return nil, 0, 0, err
				}
				f, err := os.Open(p)
				if err != nil {
					return nil, 0, 0, err
				}
				n, copyErr := io.Copy(w, f)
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
