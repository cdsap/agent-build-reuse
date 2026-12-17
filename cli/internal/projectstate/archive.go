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

type CaptureRequest struct {
	WorkspaceDir                          string
	Profile                               string
	Compatibility                         model.CompatibilityRequirements
	AllowedLogicalPaths                   []string
	RequireQuiescedHistory                bool
	IncludeKotlinIncrementalInOutputsOnly bool
	PreserveMtimes                        bool
	Compression                           string // auto (default) | fast | none
}

func shouldPreserveMtimes(req CaptureRequest) bool {
	if req.PreserveMtimes {
		return true
	}
	bs := strings.ToLower(strings.TrimSpace(req.Compatibility.BuildSystem))
	return bs == "xcode" || bs == "swiftpm" || bs == "rust" || bs == "ninja" || bs == "cmake" || bs == "go" || bs == "node"
}

type CaptureReport struct {
	Artifacts              []model.StateArtifact
	DurationMs             int64
	TotalFiles             int
	TotalUncompressedBytes int64
	TotalCompressedBytes   int64
	SkippedPaths           map[string]string
}

type RestoreRequest struct {
	WorkspaceDir             string
	Artifacts                []model.StateArtifact
	CurrentCompatibility     model.CompatibilityRequirements
	AllowExperimentalHistory bool
}

type RestoreReport struct {
	RestoredArtifacts []model.StateArtifact
	DeclinedReasons   map[string]string
	DurationMs        int64
	RestoredFiles     int
	RestoredBytes     int64
}

type RestoreLimits struct {
	MaxUncompressedBytesPerArtifact int64
	MaxEntriesPerArtifact           int
}

func DefaultRestoreLimits() RestoreLimits {
	return RestoreLimits{
		MaxUncompressedBytesPerArtifact: 2 * 1024 * 1024 * 1024,
		MaxEntriesPerArtifact:           200_000,
	}
}

const DefaultArchiveConcurrency = 16

type ArchiveProjectStateAdapter struct {
	BlobStore   store.BlobStore
	Limits      RestoreLimits
	Concurrency int
}

func NewArchiveProjectStateAdapter(bs store.BlobStore) *ArchiveProjectStateAdapter {
	return &ArchiveProjectStateAdapter{
		BlobStore:   bs,
		Limits:      DefaultRestoreLimits(),
		Concurrency: DefaultArchiveConcurrency,
	}
}

func (a *ArchiveProjectStateAdapter) workerCount(items int) int {
	n := a.Concurrency
	if n <= 0 {
		n = DefaultArchiveConcurrency
	}
	if items < n {
		return items
	}
	return n
}

func (a *ArchiveProjectStateAdapter) Capture(req CaptureRequest) (CaptureReport, error) {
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

	type validCapture struct {
		logicalPath string
		targetPath  string
		isHist      bool
		excludeKt   bool
	}
	var valid []validCapture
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
		valid = append(valid, validCapture{
			logicalPath: logicalPath,
			targetPath:  targetPath,
			isHist:      isHist,
			excludeKt:   excludeKt,
		})
	}

	type captureItem struct {
		artifact     model.StateArtifact
		files        int
		uncompressed int64
		compressed   int64
	}
	preserveMtimes := shouldPreserveMtimes(req)
	compressionMode, _ := NormalizeCompressionMode(req.Compression)
	if len(valid) > 0 {
		results := make([]captureItem, len(valid))
		err := pool.ForEachIndex(context.Background(), a.workerCount(len(valid)), len(valid), func(_ context.Context, idx int) error {
			vc := valid[idx]
			zipBytes, files, uncompressed, err := packPathToZip(wsAbs, vc.logicalPath, vc.targetPath, vc.isHist, vc.excludeKt, preserveMtimes, compressionMode)
			if err != nil {
				return err
			}
			ref, err := a.BlobStore.Put(zipBytes)
			if err != nil {
				return err
			}

			kind := "OUTPUT_ARCHIVE"
			if vc.isHist {
				kind = "INCREMENTAL_HISTORY_ARCHIVE"
			} else if strings.Contains(vc.logicalPath, "local-state") {
				kind = "LOCAL_STATE_ARCHIVE"
			}

			compat := cloneCompat(req.Compatibility)
			if vc.isHist {
				compat.RequiresSameWorkspacePath = true
				compat.WorkspacePathDigest = model.StrPtr(wsDigest)
			}

			results[idx] = captureItem{
				artifact: model.StateArtifact{
					SchemaVersion: model.SchemaVersionV1,
					Kind:          kind,
					Profile:       profile,
					LogicalPath:   vc.logicalPath,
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

func (a *ArchiveProjectStateAdapter) CheckCompatibility(
	artifact model.StateArtifact,
	current model.CompatibilityRequirements,
	currentWorkspaceDigest string,
	allowExperimentalHistory bool,
) string {
	return CheckArtifactCompatibility(artifact, current, currentWorkspaceDigest, allowExperimentalHistory)
}

func (a *ArchiveProjectStateAdapter) Restore(req RestoreRequest) RestoreReport {
	t0 := time.Now()
	wsAbs, _ := filepath.Abs(req.WorkspaceDir)
	wsAbs = filepath.Clean(wsAbs)
	curWsDigest := model.SHA256String(wsAbs)

	rep := RestoreReport{
		RestoredArtifacts: []model.StateArtifact{},
		DeclinedReasons:   map[string]string{},
	}

	type validRestore struct {
		art         model.StateArtifact
		logicalPath string
	}
	var valid []validRestore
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
		if reason := a.CheckCompatibility(art, req.CurrentCompatibility, curWsDigest, req.AllowExperimentalHistory); reason != "" {
			rep.DeclinedReasons[logicalPath] = reason
			continue
		}
		valid = append(valid, validRestore{art: art, logicalPath: logicalPath})
	}

	type restoreOutcome struct {
		files        int
		nbytes       int64
		rejectReason string
	}
	outcomes := make([]restoreOutcome, len(valid))
	if len(valid) > 0 {
		logicalPaths := make([]string, len(valid))
		for i, vr := range valid {
			logicalPaths[i] = vr.logicalPath
		}
		processOne := func(idx int) {
			vr := valid[idx]
			data, err := a.BlobStore.Get(vr.art.BlobDigest)
			if err != nil {
				if errors.Is(err, model.ErrCorruptedBlob) {
					outcomes[idx] = restoreOutcome{rejectReason: "CORRUPTED_BLOB: " + err.Error()}
				} else {
					outcomes[idx] = restoreOutcome{rejectReason: "BLOB_READ_ERROR: " + err.Error()}
				}
				return
			}
			if data == nil {
				outcomes[idx] = restoreOutcome{rejectReason: "BLOB_MISSING"}
				return
			}
			files, nbytes, rejectReason := a.extractAndInstallTransactionally(wsAbs, vr.logicalPath, data)
			outcomes[idx] = restoreOutcome{files: files, nbytes: nbytes, rejectReason: rejectReason}
		}

		if hasOverlappingRoots(logicalPaths) {
			for idx := range valid {
				processOne(idx)
			}
		} else {
			_ = pool.ForEachIndex(context.Background(), a.workerCount(len(valid)), len(valid), func(_ context.Context, idx int) error {
				processOne(idx)
				return nil
			})
		}
	}

	for idx, vr := range valid {
		oc := outcomes[idx]
		if oc.rejectReason != "" {
			rep.DeclinedReasons[vr.logicalPath] = oc.rejectReason
			continue
		}
		rep.RestoredArtifacts = append(rep.RestoredArtifacts, vr.art)
		rep.RestoredFiles += oc.files
		rep.RestoredBytes += oc.nbytes
	}

	rep.DurationMs = time.Since(t0).Milliseconds()
	return rep
}

func (a *ArchiveProjectStateAdapter) extractAndInstallTransactionally(wsAbs, ownedLogicalRoot string, zipBytes []byte) (int, int64, string) {
	ownedTarget := filepath.Clean(filepath.Join(wsAbs, filepath.FromSlash(ownedLogicalRoot)))
	if !isSubPath(wsAbs, ownedTarget) {
		return 0, 0, "OWNED_ROOT_ESCAPES_WORKSPACE"
	}

	stagingRoot, cleanupStaging, err := workspaceTempDir(wsAbs, "abr-state-restore-*")
	if err != nil {
		return 0, 0, "STAGING_DIR_ERROR: " + err.Error()
	}
	defer cleanupStaging()

	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		return 0, 0, "ARCHIVE_CORRUPT: " + err.Error()
	}

	type pendingSymlink struct {
		dest   string
		target string
	}
	var symlinks []pendingSymlink
	var fileCount int
	var totalUncompressed int64
	createdDirs := make(map[string]bool, 64)
	copyBuf := make([]byte, 128*1024)

	if len(zr.File) > a.Limits.MaxEntriesPerArtifact {
		return 0, 0, "ARCHIVE_ENTRY_LIMIT_EXCEEDED"
	}

	for _, f := range zr.File {
		rawName := f.Name
		if strings.HasPrefix(rawName, "/") || strings.Contains(rawName, "\\") || strings.ContainsRune(rawName, 0) {
			return 0, 0, "UNSAFE_ARCHIVE_PATH: " + rawName
		}
		cleanName := strings.TrimSuffix(rawName, "/")
		if cleanName == "" {
			continue
		}
		if _, err := requireValidLogicalPath(cleanName); err != nil {
			return 0, 0, "PATH_TRAVERSAL: " + rawName
		}
		if isProtectedSourceRoot(cleanName) {
			return 0, 0, "PROTECTED_SOURCE_COLLISION: " + cleanName
		}
		if cleanName != ownedLogicalRoot && !strings.HasPrefix(cleanName, ownedLogicalRoot+"/") {
			return 0, 0, fmt.Sprintf("OUTSIDE_OWNED_ROOT: %s not under %s", cleanName, ownedLogicalRoot)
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
			if reason := ValidateSafeRelativeSymlink(ownedLogicalRoot, cleanName, target); reason != "" {
				return 0, 0, reason + ": " + cleanName + " -> " + target
			}
			symlinks = append(symlinks, pendingSymlink{dest: stagedDest, target: target})
			fileCount++
			continue
		}
		if f.FileInfo().IsDir() || strings.HasSuffix(rawName, "/") {
			if !createdDirs[stagedDest] {
				if err := os.MkdirAll(stagedDest, 0o755); err != nil {
					return 0, 0, "MKDIR_FAILED: " + err.Error()
				}
				createdDirs[stagedDest] = true
			}
			continue
		}
		parentDir := filepath.Dir(stagedDest)
		if !createdDirs[parentDir] {
			if err := os.MkdirAll(parentDir, 0o755); err != nil {
				return 0, 0, "MKDIR_FAILED: " + err.Error()
			}
			createdDirs[parentDir] = true
		}
		rc, err := f.Open()
		if err != nil {
			return 0, 0, "ARCHIVE_CORRUPT: " + err.Error()
		}
		perm := os.FileMode(0o644)
		if f.Mode()&0o111 != 0 {
			perm = 0o755
		}
		outFile, err := os.OpenFile(stagedDest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
		if err != nil {
			_ = rc.Close()
			return 0, 0, "WRITE_FAILED: " + err.Error()
		}
		limited := io.LimitReader(rc, a.Limits.MaxUncompressedBytesPerArtifact-totalUncompressed+1)
		n, copyErr := io.CopyBuffer(outFile, limited, copyBuf)
		closeErr := outFile.Close()
		_ = rc.Close()
		if copyErr != nil {
			return 0, 0, "ARCHIVE_CORRUPT: " + copyErr.Error()
		}
		if closeErr != nil {
			return 0, 0, "WRITE_FAILED: " + closeErr.Error()
		}
		if !f.Modified.IsZero() && f.Modified.Year() > 1980 {
			_ = os.Chtimes(stagedDest, f.Modified, f.Modified)
		}
		totalUncompressed += n
		if totalUncompressed > a.Limits.MaxUncompressedBytesPerArtifact {
			return 0, 0, "SIZE_BOMB_LIMIT_EXCEEDED"
		}
		fileCount++
	}
	// Pass 2: create validated relative symlinks AFTER all regular files so symlinks can never redirect writes.
	for _, sl := range symlinks {
		if err := os.MkdirAll(filepath.Dir(sl.dest), 0o755); err != nil {
			return 0, 0, "MKDIR_FAILED: " + err.Error()
		}
		_ = os.Remove(sl.dest)
		if err := os.Symlink(filepath.FromSlash(sl.target), sl.dest); err != nil {
			return 0, 0, "SYMLINK_CREATE_FAILED: " + err.Error()
		}
	}

	if reject := installStagedRootTransactionally(wsAbs, stagingRoot, ownedLogicalRoot, ownedTarget); reject != "" {
		return 0, 0, reject
	}
	return fileCount, totalUncompressed, ""
}

func validateCaptureRoot(wsAbs, rawLogical, profile string, req CaptureRequest) (logicalPath, targetPath string, isHist, excludeKt bool, skipReason string) {
	lp, err := requireValidLogicalPath(rawLogical)
	if err != nil {
		return "", "", false, false, "INVALID_LOGICAL_PATH"
	}
	if isForbiddenRoot(lp, profile) {
		return lp, "", false, false, "FORBIDDEN_ROOT_FOR_PROFILE"
	}
	tp := filepath.Clean(filepath.Join(wsAbs, filepath.FromSlash(lp)))
	if !isSubPath(wsAbs, tp) {
		return lp, "", false, false, "ESCAPES_WORKSPACE"
	}
	if hasSymlinkParent(wsAbs, tp) {
		return lp, "", false, false, "SYMLINK_PARENT_REJECTED"
	}
	info, err := os.Lstat(tp)
	if err != nil {
		return lp, "", false, false, "NOT_FOUND"
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return lp, "", false, false, "SYMLINK_REJECTED"
	}
	isHist = isGradleHistoryPath(lp)
	if isHist && profile != ProfileIncrementalExperimental {
		return lp, "", isHist, false, "HISTORY_REQUIRES_INCREMENTAL_EXPERIMENTAL_PROFILE"
	}
	if isHist && req.RequireQuiescedHistory {
		q := ValidateHistoryRoot(tp)
		if !q.IsQuiesced() {
			return lp, "", isHist, false, q.Status + ": " + q.Detail
		}
	}
	excludeKt = profile == ProfileOutputsOnly && !req.IncludeKotlinIncrementalInOutputsOnly
	if excludeKt && isKotlinIncrementalPath(lp) {
		return lp, "", isHist, excludeKt, "KOTLIN_IC_EXCLUDED_IN_OUTPUTS_ONLY"
	}
	return lp, tp, isHist, excludeKt, ""
}

func installStagedRootTransactionally(wsAbs, stagingRoot, ownedLogicalRoot, ownedTarget string) string {
	if hasSymlinkParent(wsAbs, ownedTarget) {
		return "SYMLINK_PARENT_REJECTED"
	}
	backupDir, cleanupBackup, err := workspaceTempDir(wsAbs, "abr-state-backup-*")
	if err != nil {
		return "BACKUP_DIR_ERROR: " + err.Error()
	}
	defer cleanupBackup()

	stagedOwned := filepath.Join(stagingRoot, filepath.FromSlash(ownedLogicalRoot))
	backupOwned := filepath.Join(backupDir, "previous")
	_, statErr := os.Lstat(ownedTarget)
	hadExisting := statErr == nil

	if hadExisting {
		if err := moveCrossDeviceSafe(ownedTarget, backupOwned); err != nil {
			return "BACKUP_MOVE_FAILED: " + err.Error()
		}
	}
	if _, err := os.Lstat(stagedOwned); err == nil {
		if err := os.MkdirAll(filepath.Dir(ownedTarget), 0o755); err != nil {
			if hadExisting {
				_ = moveCrossDeviceSafe(backupOwned, ownedTarget)
			}
			return "INSTALL_FAILED_ROLLED_BACK: " + err.Error()
		}
		if err := moveCrossDeviceSafe(stagedOwned, ownedTarget); err != nil {
			_ = os.RemoveAll(ownedTarget)
			if hadExisting {
				_ = moveCrossDeviceSafe(backupOwned, ownedTarget)
			}
			return "INSTALL_FAILED_ROLLED_BACK: " + err.Error()
		}
	}
	return ""
}

func packPathToZip(wsAbs, ownedLogicalRoot, targetPath string, isHistoryRoot, excludeKotlinIc, preserveMtimes bool, compressionMode string) ([]byte, int, int64, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	registerFastDeflate(zw)
	copyBuf := make([]byte, 128*1024)
	var files int
	var uncompressed int64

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
		if isExcludedFile(rel, isHistoryRoot, excludeKotlinIc) {
			continue
		}
		info, err := os.Lstat(p)
		if err != nil {
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			linkTarget, lerr := os.Readlink(p)
			linkTarget = filepath.ToSlash(linkTarget)
			if lerr != nil || ValidateSafeRelativeSymlink(ownedLogicalRoot, rel, linkTarget) != "" {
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
			hdr := &zip.FileHeader{Name: rel, Method: zipMethodForFile(rel, compressionMode)}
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
