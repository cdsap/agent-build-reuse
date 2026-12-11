package projectstate

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

const (
	ProfileOutputsOnly             = "outputs-only"
	ProfileIncrementalExperimental = "incremental-experimental"
	MinGradleLockHeaderBytes       = 17
)

var protectedTopLevel = map[string]bool{
	".git":               true,
	"src":                true,
	"gradle":             true,
	"gradlew":            true,
	"gradlew.bat":        true,
	"settings.gradle":    true,
	"settings.gradle.kts": true,
	"build.gradle":       true,
	"build.gradle.kts":   true,
	"gradle.properties":  true,
}

type QuiescenceResult struct {
	Status       string
	CheckedLocks int
	Detail       string
}

func (q QuiescenceResult) IsQuiesced() bool { return q.Status == "QUIESCED" }

// ValidateHistoryRoot ensures Gradle PersistentCache locks are cleanly quiesced (ABR-14).
func ValidateHistoryRoot(historyRoot string) QuiescenceResult {
	if _, err := os.Lstat(historyRoot); err != nil {
		return QuiescenceResult{Status: "INVALID_HISTORY_LOCK", Detail: "History root does not exist: " + historyRoot}
	}
	var lockFiles []string
	hasBin := false
	_ = filepath.WalkDir(historyRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		name := d.Name()
		if strings.HasSuffix(name, ".lock") {
			lockFiles = append(lockFiles, p)
		} else if strings.HasSuffix(name, ".bin") {
			hasBin = true
		}
		return nil
	})
	if hasBin && len(lockFiles) == 0 {
		return QuiescenceResult{
			Status: "INVALID_HISTORY_LOCK",
			Detail: "PersistentCache .bin files exist without required .lock headers",
		}
	}
	sort.Strings(lockFiles)
	for _, lf := range lockFiles {
		info, err := os.Stat(lf)
		if err != nil || info.Size() < MinGradleLockHeaderBytes {
			sz := int64(0)
			if info != nil {
				sz = info.Size()
			}
			return QuiescenceResult{
				Status:       "INVALID_HISTORY_LOCK",
				CheckedLocks: len(lockFiles),
				Detail:       fmt.Sprintf("Lock header too small (%dB < %dB): %s", sz, MinGradleLockHeaderBytes, filepath.Base(lf)),
			}
		}
		if !probeExclusiveOSLock(lf) {
			return QuiescenceResult{
				Status:       "DAEMON_NOT_QUIESCED",
				CheckedLocks: len(lockFiles),
				Detail:       "Active OS lock held on " + filepath.Base(lf) + "; stop Gradle daemon (--stop) before capture",
			}
		}
	}
	return QuiescenceResult{
		Status:       "QUIESCED",
		CheckedLocks: len(lockFiles),
		Detail:       fmt.Sprintf("All %d lock header(s) verified quiesced", len(lockFiles)),
	}
}

func QuiesceGradleDaemons(workspaceDir string) bool {
	wrapperName := "gradlew"
	if runtime.GOOS == "windows" {
		wrapperName = "gradlew.bat"
	}
	wrapper := filepath.Join(workspaceDir, wrapperName)
	if _, err := os.Stat(wrapper); err != nil {
		return false
	}
	cmd := exec.Command(wrapper, "--stop")
	cmd.Dir = workspaceDir
	return cmd.Run() == nil
}

// Capture & Restore

type CaptureRequest struct {
	WorkspaceDir                          string
	Profile                               string
	Compatibility                         model.CompatibilityRequirements
	AllowedLogicalPaths                   []string
	RequireQuiescedHistory                bool
	IncludeKotlinIncrementalInOutputsOnly bool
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
		MaxUncompressedBytesPerArtifact: 512 * 1024 * 1024,
		MaxEntriesPerArtifact:           100_000,
	}
}

type ArchiveProjectStateAdapter struct {
	BlobStore store.BlobStore
	Limits    RestoreLimits
}

func NewArchiveProjectStateAdapter(bs store.BlobStore) *ArchiveProjectStateAdapter {
	return &ArchiveProjectStateAdapter{BlobStore: bs, Limits: DefaultRestoreLimits()}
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

	for _, rawLogical := range sortedPaths {
		logicalPath, err := model.RequireValidLogicalPath(rawLogical)
		if err != nil {
			rep.SkippedPaths[rawLogical] = "INVALID_LOGICAL_PATH"
			continue
		}
		if isForbiddenRoot(logicalPath, profile) {
			rep.SkippedPaths[logicalPath] = "FORBIDDEN_ROOT_FOR_PROFILE"
			continue
		}
		targetPath := filepath.Clean(filepath.Join(wsAbs, filepath.FromSlash(logicalPath)))
		if !isSubPath(wsAbs, targetPath) {
			rep.SkippedPaths[logicalPath] = "ESCAPES_WORKSPACE"
			continue
		}
		info, err := os.Lstat(targetPath)
		if err != nil {
			rep.SkippedPaths[logicalPath] = "NOT_FOUND"
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			rep.SkippedPaths[logicalPath] = "SYMLINK_REJECTED"
			continue
		}

		isHist := isGradleHistoryPath(logicalPath)
		if isHist && profile != ProfileIncrementalExperimental {
			rep.SkippedPaths[logicalPath] = "HISTORY_REQUIRES_INCREMENTAL_EXPERIMENTAL_PROFILE"
			continue
		}
		if isHist && req.RequireQuiescedHistory {
			q := ValidateHistoryRoot(targetPath)
			if !q.IsQuiesced() {
				rep.SkippedPaths[logicalPath] = q.Status + ": " + q.Detail
				continue
			}
		}

		excludeKt := profile == ProfileOutputsOnly && !req.IncludeKotlinIncrementalInOutputsOnly
		if excludeKt && isKotlinIncrementalPath(logicalPath) {
			rep.SkippedPaths[logicalPath] = "KOTLIN_IC_EXCLUDED_IN_OUTPUTS_ONLY"
			continue
		}

		zipBytes, files, uncompressed, err := packPathToZip(wsAbs, targetPath, isHist, excludeKt)
		if err != nil {
			return CaptureReport{}, err
		}
		ref, err := a.BlobStore.Put(zipBytes)
		if err != nil {
			return CaptureReport{}, err
		}

		kind := "OUTPUT_ARCHIVE"
		if isHist {
			kind = "INCREMENTAL_HISTORY_ARCHIVE"
		} else if strings.Contains(logicalPath, "local-state") {
			kind = "LOCAL_STATE_ARCHIVE"
		}

		compat := req.Compatibility
		if compat.PluginVersions == nil {
			compat.PluginVersions = map[string]string{}
		}
		if isHist {
			compat.RequiresSameWorkspacePath = true
			compat.WorkspacePathDigest = model.StrPtr(wsDigest)
		}

		rep.Artifacts = append(rep.Artifacts, model.StateArtifact{
			SchemaVersion: model.SchemaVersionV1,
			Kind:          kind,
			Profile:       profile,
			LogicalPath:   logicalPath,
			BlobDigest:    ref.Digest,
			SizeBytes:     ref.SizeBytes,
			Compatibility: compat,
		})
		rep.TotalFiles += files
		rep.TotalUncompressedBytes += uncompressed
		rep.TotalCompressedBytes += ref.SizeBytes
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
	req := artifact.Compatibility
	isHist := artifact.Kind == "INCREMENTAL_HISTORY_ARCHIVE" || artifact.Profile == ProfileIncrementalExperimental

	if isHist && !allowExperimentalHistory {
		return "EXPERIMENTAL_HISTORY_NOT_ENABLED"
	}
	if req.GradleVersion != current.GradleVersion {
		return fmt.Sprintf("INCOMPATIBLE_GRADLE_VERSION: expected=%s actual=%s", req.GradleVersion, current.GradleVersion)
	}
	if req.JavaMajorVersion != current.JavaMajorVersion {
		return fmt.Sprintf("INCOMPATIBLE_JAVA_VERSION: expected=%s actual=%s", req.JavaMajorVersion, current.JavaMajorVersion)
	}
	if req.OSFamily != current.OSFamily || req.OSArch != current.OSArch {
		return fmt.Sprintf("INCOMPATIBLE_OS_ARCH: expected=%s/%s actual=%s/%s", req.OSFamily, req.OSArch, current.OSFamily, current.OSArch)
	}
	if req.ExtraEnvironmentDigest != nil && (current.ExtraEnvironmentDigest == nil || *req.ExtraEnvironmentDigest != *current.ExtraEnvironmentDigest) {
		return "INCOMPATIBLE_ENVIRONMENT_DIGEST"
	}
	if isHist {
		if req.JavaVendor != current.JavaVendor {
			return fmt.Sprintf("INCOMPATIBLE_JAVA_VENDOR: expected=%s actual=%s", req.JavaVendor, current.JavaVendor)
		}
		if !mapsEqual(req.PluginVersions, current.PluginVersions) {
			return "INCOMPATIBLE_PLUGIN_VERSIONS"
		}
		if req.RequiresSameWorkspacePath && (req.WorkspacePathDigest == nil || *req.WorkspacePathDigest != currentWorkspaceDigest) {
			return "INCOMPATIBLE_WORKSPACE_PATH"
		}
	}
	return ""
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
		if reason := a.CheckCompatibility(art, req.CurrentCompatibility, curWsDigest, req.AllowExperimentalHistory); reason != "" {
			rep.DeclinedReasons[logicalPath] = reason
			continue
		}
		archiveBytes, err := a.BlobStore.Get(art.BlobDigest)
		if err != nil {
			if errors.Is(err, model.ErrCorruptedBlob) {
				rep.DeclinedReasons[logicalPath] = "CORRUPTED_BLOB: " + err.Error()
			} else {
				rep.DeclinedReasons[logicalPath] = "BLOB_READ_ERROR: " + err.Error()
			}
			continue
		}
		if archiveBytes == nil {
			rep.DeclinedReasons[logicalPath] = "BLOB_MISSING"
			continue
		}
		files, nbytes, rejectReason := a.extractAndInstallTransactionally(wsAbs, logicalPath, archiveBytes)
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

func (a *ArchiveProjectStateAdapter) extractAndInstallTransactionally(wsAbs, ownedLogicalRoot string, zipBytes []byte) (int, int64, string) {
	ownedTarget := filepath.Clean(filepath.Join(wsAbs, filepath.FromSlash(ownedLogicalRoot)))
	if !isSubPath(wsAbs, ownedTarget) {
		return 0, 0, "OWNED_ROOT_ESCAPES_WORKSPACE"
	}

	stagingRoot, err := os.MkdirTemp("", "abr-state-restore-*")
	if err != nil {
		return 0, 0, "STAGING_DIR_ERROR: " + err.Error()
	}
	defer os.RemoveAll(stagingRoot)

	backupDir, err := os.MkdirTemp("", "abr-state-backup-*")
	if err != nil {
		return 0, 0, "BACKUP_DIR_ERROR: " + err.Error()
	}
	defer os.RemoveAll(backupDir)

	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		return 0, 0, "ARCHIVE_CORRUPT: " + err.Error()
	}

	var fileCount int
	var totalUncompressed int64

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
		if _, err := model.RequireValidLogicalPath(cleanName); err != nil {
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
		limited := io.LimitReader(rc, a.Limits.MaxUncompressedBytesPerArtifact-totalUncompressed+1)
		n, copyErr := io.Copy(outFile, limited)
		_ = outFile.Close()
		_ = rc.Close()
		if copyErr != nil {
			return 0, 0, "ARCHIVE_CORRUPT: " + copyErr.Error()
		}
		totalUncompressed += n
		if totalUncompressed > a.Limits.MaxUncompressedBytesPerArtifact {
			return 0, 0, "SIZE_BOMB_LIMIT_EXCEEDED"
		}
		fileCount++
	}

	// Phase 2: Transactional swap with rollback backup
	stagedOwned := filepath.Join(stagingRoot, filepath.FromSlash(ownedLogicalRoot))
	backupOwned := filepath.Join(backupDir, "previous")
	_, statErr := os.Lstat(ownedTarget)
	hadExisting := statErr == nil

	if hadExisting {
		if err := moveCrossDeviceSafe(ownedTarget, backupOwned); err != nil {
			return 0, 0, "BACKUP_MOVE_FAILED: " + err.Error()
		}
	}
	if _, err := os.Lstat(stagedOwned); err == nil {
		if err := os.MkdirAll(filepath.Dir(ownedTarget), 0o755); err != nil {
			if hadExisting {
				_ = moveCrossDeviceSafe(backupOwned, ownedTarget)
			}
			return 0, 0, "INSTALL_FAILED_ROLLED_BACK: " + err.Error()
		}
		if err := moveCrossDeviceSafe(stagedOwned, ownedTarget); err != nil {
			_ = os.RemoveAll(ownedTarget)
			if hadExisting {
				_ = moveCrossDeviceSafe(backupOwned, ownedTarget)
			}
			return 0, 0, "INSTALL_FAILED_ROLLED_BACK: " + err.Error()
		}
	}
	return fileCount, totalUncompressed, ""
}

// SelectiveRestoreEstimator mirrors Kotlin ABR-11 / ABR-16 critical-path cost/benefit gate.

const (
	RecommendRestoreFullProfile = "RESTORE_FULL_PROFILE"
	RecommendSkipRestore        = "SKIP_RESTORE_USE_NORMAL_BUILD"
)

type CostBenefitEstimate struct {
	Recommendation         string
	EstimatedTransferMs    int64
	EstimatedTotalRestoreMs int64
	CriticalPathSavingsMs  int64
	NetGainMs              int64
	Reason                 string
}

func EvaluateSelectiveRestore(
	transferBytes int64,
	effectiveThroughputBytesPerSec int64,
	verifyAndUnpackMs int64,
	measuredCriticalPathAvoidedMs int64,
	dependencyClosureCoherent bool,
	minNetGainMs int64,
) CostBenefitEstimate {
	if !dependencyClosureCoherent {
		return CostBenefitEstimate{
			Recommendation:        RecommendSkipRestore,
			CriticalPathSavingsMs: measuredCriticalPathAvoidedMs,
			NetGainMs:             -verifyAndUnpackMs,
			Reason:                "INCOHERENT_DEPENDENCY_CLOSURE",
		}
	}
	if effectiveThroughputBytesPerSec < 1 {
		effectiveThroughputBytesPerSec = 1
	}
	transferMs := (transferBytes * 1000) / effectiveThroughputBytesPerSec
	totalRestoreMs := transferMs + verifyAndUnpackMs
	netGain := measuredCriticalPathAvoidedMs - totalRestoreMs
	if netGain >= minNetGainMs {
		return CostBenefitEstimate{
			Recommendation:         RecommendRestoreFullProfile,
			EstimatedTransferMs:    transferMs,
			EstimatedTotalRestoreMs: totalRestoreMs,
			CriticalPathSavingsMs:  measuredCriticalPathAvoidedMs,
			NetGainMs:              netGain,
			Reason:                 fmt.Sprintf("NET_CRITICAL_PATH_GAIN_%dMS", netGain),
		}
	}
	return CostBenefitEstimate{
		Recommendation:         RecommendSkipRestore,
		EstimatedTransferMs:    transferMs,
		EstimatedTotalRestoreMs: totalRestoreMs,
		CriticalPathSavingsMs:  measuredCriticalPathAvoidedMs,
		NetGainMs:              netGain,
		Reason:                 "RESTORE_OVERHEAD_EXCEEDS_THRESHOLD",
	}
}

// Helpers

func packPathToZip(wsAbs, targetPath string, isHistoryRoot, excludeKotlinIc bool) ([]byte, int, int64, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	var files int
	var uncompressed int64

	var paths []string
	err := filepath.WalkDir(targetPath, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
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
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if info.IsDir() {
			hdr := &zip.FileHeader{Name: rel + "/", Method: zip.Deflate}
			hdr.Modified = time.Unix(0, 0).UTC()
			if _, err := zw.CreateHeader(hdr); err != nil {
				return nil, 0, 0, err
			}
		} else if info.Mode().IsRegular() {
			data, err := os.ReadFile(p)
			if err != nil {
				return nil, 0, 0, err
			}
			hdr := &zip.FileHeader{Name: rel, Method: zip.Deflate}
			hdr.Modified = time.Unix(0, 0).UTC()
			w, err := zw.CreateHeader(hdr)
			if err != nil {
				return nil, 0, 0, err
			}
			if _, err := w.Write(data); err != nil {
				return nil, 0, 0, err
			}
			files++
			uncompressed += int64(len(data))
		}
	}
	if err := zw.Close(); err != nil {
		return nil, 0, 0, err
	}
	return buf.Bytes(), files, uncompressed, nil
}

func isGradleHistoryPath(logicalPath string) bool {
	for _, seg := range strings.Split(logicalPath, "/") {
		if seg == ".gradle" {
			return true
		}
	}
	return false
}

func isKotlinIncrementalPath(rel string) bool {
	return rel == "build/kotlin" ||
		strings.HasPrefix(rel, "build/kotlin/") ||
		strings.HasSuffix(rel, "/build/kotlin") ||
		strings.Contains(rel, "/build/kotlin/")
}

func isForbiddenRoot(logicalPath, profile string) bool {
	if isProtectedSourceRoot(logicalPath) {
		return true
	}
	if strings.Contains(logicalPath, ".gradle/configuration-cache") {
		return true
	}
	if strings.HasPrefix(logicalPath, ".agent-build-reuse") {
		return true
	}
	if profile == ProfileOutputsOnly && isGradleHistoryPath(logicalPath) {
		return true
	}
	return false
}

func isProtectedSourceRoot(logicalPath string) bool {
	first := strings.Split(logicalPath, "/")[0]
	if protectedTopLevel[first] {
		return true
	}
	if strings.HasSuffix(logicalPath, ".gradle") || strings.HasSuffix(logicalPath, ".gradle.kts") {
		return true
	}
	if strings.Contains(logicalPath, "/src/") || strings.HasSuffix(logicalPath, "/src") {
		return true
	}
	if strings.HasSuffix(logicalPath, ".pem") || strings.HasSuffix(logicalPath, ".key") || strings.HasSuffix(logicalPath, ".env") {
		return true
	}
	return false
}

func isExcludedFile(rel string, isHistoryRoot, excludeKotlinIc bool) bool {
	name := rel
	if idx := strings.LastIndexByte(rel, '/'); idx >= 0 {
		name = rel[idx+1:]
	}
	if name == "gc.properties" || name == "credentials.json" {
		return true
	}
	if strings.HasSuffix(name, ".pem") || strings.HasSuffix(name, ".key") || strings.HasPrefix(name, ".env") {
		return true
	}
	if strings.Contains(rel, ".gradle/configuration-cache") {
		return true
	}
	if excludeKotlinIc && !isHistoryRoot && isKotlinIncrementalPath(rel) {
		return true
	}
	if !isHistoryRoot && strings.HasSuffix(name, ".lock") {
		return true
	}
	return false
}

func isSubPath(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	return rel == "." || (!strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel))
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

func moveCrossDeviceSafe(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	// Fallback for cross-filesystem tmp -> workspace moves (e.g., /tmp tmpfs -> workspace ext4 in Linux containers)
	if err := copyRecursive(src, dst); err != nil {
		return err
	}
	return os.RemoveAll(src)
}

func copyRecursive(src, dst string) error {
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if info.IsDir() {
		if err := os.MkdirAll(dst, info.Mode().Perm()); err != nil {
			return err
		}
		entries, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if err := copyRecursive(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
				return err
			}
		}
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}
