package projectstate

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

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

	preserveMtimes := shouldPreserveMtimes(req)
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
					entries, srcPaths, err := scanCASRoot(wsAbs, vr.logicalPath, vr.targetPath, vr.isHist, vr.excludeKt, preserveMtimes)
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
				batches   [][]string
				curBatch  []string
				curBytes  int64
				oversized []string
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

func scanCASRoot(wsAbs, ownedLogicalRoot, targetPath string, isHistoryRoot, excludeKotlinIc, preserveMtimes bool) ([]CASFileEntry, map[string]scannedFileMeta, error) {
	var paths []string
	err := filepath.WalkDir(targetPath, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if d.IsDir() {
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
		if err != nil {
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			linkTarget, lerr := os.Readlink(p)
			linkTarget = filepath.ToSlash(linkTarget)
			if lerr != nil || ValidateSafeRelativeSymlink(ownedLogicalRoot, rel, linkTarget) != "" {
				continue
			}
			entries = append(entries, CASFileEntry{
				Path:          rel,
				SymlinkTarget: linkTarget,
			})
			continue
		}
		if !info.Mode().IsRegular() {
			continue
		}
		digest, sz, err := hashFileStreaming(p)
		if err != nil {
			return nil, nil, err
		}
		sources[digest] = scannedFileMeta{path: p, size: sz}
		var mtimeNano int64
		if preserveMtimes {
			mtimeNano = info.ModTime().UTC().UnixNano()
		}
		entries = append(entries, CASFileEntry{
			Path:            rel,
			BlobDigest:      digest,
			SizeBytes:       sz,
			Executable:      info.Mode().Perm()&0o111 != 0,
			ModTimeUnixNano: mtimeNano,
		})
	}
	return entries, sources, nil
}
