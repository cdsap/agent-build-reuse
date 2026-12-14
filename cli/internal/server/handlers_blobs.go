package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

const (
	defaultCasMissingConcurrency   = 32
	defaultBlobSpoolThresholdBytes = 4 * 1024 * 1024 // 4 MiB
	defaultMaxCasMissingDigests    = 50_000
)

type spooledPayload struct {
	mem    []byte
	file   *os.File
	size   int64
	digest string
}

func (p *spooledPayload) Close() {
	if p.file != nil {
		name := p.file.Name()
		_ = p.file.Close()
		_ = os.Remove(name)
		p.file = nil
	}
	p.mem = nil
}

func (p *spooledPayload) Reader() (io.Reader, error) {
	if p.file != nil {
		if _, err := p.file.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
		return p.file, nil
	}
	return bytes.NewReader(p.mem), nil
}

// spoolAndHash reads up to limit bytes from r while computing SHA-256.
// Payloads <= memThreshold stay in memory; larger payloads spill to a temp file so
// memory-constrained servers (e.g. Cloud Run 512Mi) never OOM on large blobs.
func spoolAndHash(r io.Reader, limit, memThreshold int64) (*spooledPayload, error) {
	if limit <= 0 {
		limit = 512 * 1024 * 1024
	}
	if memThreshold <= 0 {
		memThreshold = defaultBlobSpoolThresholdBytes
	}
	hasher := sha256.New()
	limited := io.LimitReader(r, limit+1)

	var (
		buf     bytes.Buffer
		tmpFile *os.File
		total   int64
		scratch = make([]byte, 32*1024)
	)
	for {
		n, err := limited.Read(scratch)
		if n > 0 {
			chunk := scratch[:n]
			total += int64(n)
			if total > limit {
				if tmpFile != nil {
					name := tmpFile.Name()
					_ = tmpFile.Close()
					_ = os.Remove(name)
				}
				return nil, fmt.Errorf("request body exceeds limit of %d bytes", limit)
			}
			_, _ = hasher.Write(chunk)
			if tmpFile == nil && total > memThreshold {
				tmpFile, err = os.CreateTemp("", "abr-srv-blob-*")
				if err != nil {
					return nil, err
				}
				if buf.Len() > 0 {
					if _, werr := tmpFile.Write(buf.Bytes()); werr != nil {
						name := tmpFile.Name()
						_ = tmpFile.Close()
						_ = os.Remove(name)
						return nil, werr
					}
					buf.Reset()
				}
			}
			if tmpFile != nil {
				if _, werr := tmpFile.Write(chunk); werr != nil {
					name := tmpFile.Name()
					_ = tmpFile.Close()
					_ = os.Remove(name)
					return nil, werr
				}
			} else {
				_, _ = buf.Write(chunk)
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			if tmpFile != nil {
				name := tmpFile.Name()
				_ = tmpFile.Close()
				_ = os.Remove(name)
			}
			return nil, err
		}
	}
	p := &spooledPayload{
		size:   total,
		digest: model.SHA256Prefix + hex.EncodeToString(hasher.Sum(nil)),
	}
	if tmpFile != nil {
		p.file = tmpFile
	} else {
		p.mem = buf.Bytes()
	}
	return p, nil
}

func (s *ScopedServer) handleBlob(w http.ResponseWriter, r *http.Request, tok *ScopedToken, segments []string) {
	if len(segments) == 6 && segments[3] == "sha256" && segments[5] == "upload-url" {
		s.handleBlobUploadURL(w, r, tok, segments[4])
		return
	}
	if len(segments) != 5 || segments[3] != "sha256" {
		s.respondText(w, r, tok.Subject, http.StatusNotFound, "Invalid blob path")
		return
	}
	digest := model.SHA256Prefix + segments[4]
	hexPart, err := model.SHA256Hex(digest)
	if err != nil {
		s.respondText(w, r, tok.Subject, http.StatusBadRequest, err.Error())
		return
	}
	objKey := blobObjectKey(hexPart)

	switch r.Method {
	case http.MethodPut:
		if !tok.HasRole(RoleProducerWrite) && !tok.HasRole(RolePromoterBind) {
			s.respondText(w, r, tok.Subject, http.StatusForbidden, "Write role required")
			return
		}
		spooled, err := spoolAndHash(r.Body, s.MaxBodyBytes, s.BlobSpoolThresholdBytes)
		if err != nil {
			s.respondText(w, r, tok.Subject, http.StatusRequestEntityTooLarge, err.Error())
			return
		}
		defer spooled.Close()
		if spooled.digest != digest {
			s.respondText(w, r, tok.Subject, http.StatusBadRequest, fmt.Sprintf("Digest mismatch: expected %s got %s", digest, spooled.digest))
			return
		}
		if spooled.file != nil {
			if streaming, ok := s.Objects.(store.StreamingObjectStore); ok {
				rd, err := spooled.Reader()
				if err != nil {
					s.mapError(w, r, tok.Subject, err)
					return
				}
				if err := streaming.PutObjectIfAbsentStream(objKey, rd, spooled.size, "application/octet-stream"); err != nil && !errors.Is(err, model.ErrConflict) {
					s.mapError(w, r, tok.Subject, err)
					return
				}
			} else {
				rd, err := spooled.Reader()
				if err != nil {
					s.mapError(w, r, tok.Subject, err)
					return
				}
				data, err := io.ReadAll(rd)
				if err != nil {
					s.mapError(w, r, tok.Subject, err)
					return
				}
				if err := s.Objects.PutObjectIfAbsent(objKey, data, "application/octet-stream"); err != nil {
					s.mapError(w, r, tok.Subject, err)
					return
				}
			}
		} else {
			if err := s.Objects.PutObjectIfAbsent(objKey, spooled.mem, "application/octet-stream"); err != nil {
				s.mapError(w, r, tok.Subject, err)
				return
			}
		}
		s.markBlobExists(objKey)
		s.Metrics.BlobUploads.Add(1)
		s.Metrics.BlobBytesUploaded.Add(spooled.size)
		s.respondText(w, r, tok.Subject, http.StatusCreated, digest)

	case http.MethodGet:
		// ABR-40: Optional direct-to-GCS V4 Signed URL 307 redirect for large blobs.
		if s.DirectDownloadThresholdBytes > 0 {
			if su, ok := s.Objects.(store.SignedURLObjectStore); ok {
				sz, exists, err := su.ObjectSize(objKey)
				if err != nil {
					s.mapError(w, r, tok.Subject, err)
					return
				}
				if !exists {
					s.Metrics.BlobMisses.Add(1)
					s.respondText(w, r, tok.Subject, http.StatusNotFound, "Not found")
					return
				}
				if sz >= s.DirectDownloadThresholdBytes {
					ttl := s.DirectDownloadTTL
					if ttl <= 0 {
						ttl = 5 * time.Minute
					}
					if signedURL, serr := su.SignedDownloadURL(objKey, ttl); serr == nil && signedURL != "" {
						s.markBlobExists(objKey)
						s.Metrics.BlobHits.Add(1)
						s.Metrics.BlobBytesDownloaded.Add(sz)
						s.Metrics.DirectRedirects.Add(1)
						s.recordAudit(tok.Subject, r.Method, r.URL.Path, http.StatusTemporaryRedirect)
						w.Header().Set("Location", signedURL)
						w.Header().Set("Cache-Control", "private, no-store")
						w.WriteHeader(http.StatusTemporaryRedirect)
						return
					}
				}
			}
		}
		if streaming, ok := s.Objects.(store.StreamingObjectStore); ok {
			rc, _, err := streaming.GetObjectStream(objKey)
			if err != nil {
				s.mapError(w, r, tok.Subject, err)
				return
			}
			if rc == nil {
				s.Metrics.BlobMisses.Add(1)
				s.respondText(w, r, tok.Subject, http.StatusNotFound, "Not found")
				return
			}
			spooled, err := spoolAndHash(rc, s.MaxBodyBytes, s.BlobSpoolThresholdBytes)
			_ = rc.Close()
			if err != nil {
				s.mapError(w, r, tok.Subject, err)
				return
			}
			defer spooled.Close()
			if spooled.digest != digest {
				s.respondText(w, r, tok.Subject, http.StatusUnprocessableEntity, fmt.Sprintf("Corrupted blob %s (actual %s)", digest, spooled.digest))
				return
			}
			s.markBlobExists(objKey)
			s.Metrics.BlobHits.Add(1)
			s.Metrics.BlobBytesDownloaded.Add(spooled.size)
			if spooled.file != nil {
				rd, err := spooled.Reader()
				if err != nil {
					s.mapError(w, r, tok.Subject, err)
					return
				}
				s.recordAudit(tok.Subject, r.Method, r.URL.Path, http.StatusOK)
				w.Header().Set("Content-Type", "application/octet-stream")
				w.Header().Set("Content-Length", strconv.FormatInt(spooled.size, 10))
				w.WriteHeader(http.StatusOK)
				_, _ = io.Copy(w, rd)
				return
			}
			s.respondBytes(w, r, tok.Subject, http.StatusOK, spooled.mem, "application/octet-stream")
			return
		}
		data, err := s.Objects.GetObject(objKey)
		if err != nil {
			s.mapError(w, r, tok.Subject, err)
			return
		}
		if data == nil {
			s.Metrics.BlobMisses.Add(1)
			s.respondText(w, r, tok.Subject, http.StatusNotFound, "Not found")
			return
		}
		if actual := model.SHA256Bytes(data); actual != digest {
			s.respondText(w, r, tok.Subject, http.StatusUnprocessableEntity, fmt.Sprintf("Corrupted blob %s (actual %s)", digest, actual))
			return
		}
		s.markBlobExists(objKey)
		s.Metrics.BlobHits.Add(1)
		s.Metrics.BlobBytesDownloaded.Add(int64(len(data)))
		s.respondBytes(w, r, tok.Subject, http.StatusOK, data, "application/octet-stream")

	case http.MethodHead:
		exists, err := s.blobExists(objKey)
		if err != nil {
			s.mapError(w, r, tok.Subject, err)
			return
		}
		status := http.StatusNotFound
		if exists {
			status = http.StatusOK
		}
		s.recordAudit(tok.Subject, r.Method, r.URL.Path, status)
		w.WriteHeader(status)

	default:
		s.respondText(w, r, tok.Subject, http.StatusMethodNotAllowed, "Method not allowed")
	}
}

// handleBlobUploadURL mints a short-lived GCS V4 Signed PUT URL so large producer uploads
// bypass HTTP proxy body limits (e.g. Cloud Run's 32 MiB HTTP/1.1 request cap) and stream
// directly to GCS. If the content-addressed blob already exists, returns {"exists":true}.
func (s *ScopedServer) handleBlobUploadURL(w http.ResponseWriter, r *http.Request, tok *ScopedToken, rawHex string) {
	if r.Method != http.MethodPost {
		s.respondText(w, r, tok.Subject, http.StatusMethodNotAllowed, "Method not allowed")
		return
	}
	if !tok.HasRole(RoleProducerWrite) && !tok.HasRole(RolePromoterBind) {
		s.respondText(w, r, tok.Subject, http.StatusForbidden, "Write role required")
		return
	}
	digest := model.SHA256Prefix + rawHex
	hexPart, err := model.SHA256Hex(digest)
	if err != nil {
		s.respondText(w, r, tok.Subject, http.StatusBadRequest, err.Error())
		return
	}
	su, ok := s.Objects.(store.SignedUploadURLObjectStore)
	if !ok {
		s.respondText(w, r, tok.Subject, http.StatusNotImplemented, "Direct signed upload not supported by backing store")
		return
	}
	objKey := blobObjectKey(hexPart)
	exists, err := s.blobExists(objKey)
	if err != nil {
		s.mapError(w, r, tok.Subject, err)
		return
	}
	if exists {
		payload, _ := json.Marshal(map[string]any{"exists": true})
		w.Header().Set("Cache-Control", "private, no-store")
		s.respondBytes(w, r, tok.Subject, http.StatusOK, payload, "application/json")
		return
	}
	ttl := s.DirectDownloadTTL
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	signedURL, err := su.SignedUploadURL(objKey, ttl)
	if err != nil || signedURL == "" {
		s.respondText(w, r, tok.Subject, http.StatusNotImplemented, "Direct signed upload not configured")
		return
	}
	s.Metrics.DirectUploadURLs.Add(1)
	payload, _ := json.Marshal(map[string]any{
		"exists":    false,
		"uploadUrl": signedURL,
		"method":    http.MethodPut,
	})
	w.Header().Set("Cache-Control", "private, no-store")
	s.respondBytes(w, r, tok.Subject, http.StatusOK, payload, "application/json")
}

func (s *ScopedServer) handleCas(w http.ResponseWriter, r *http.Request, tok *ScopedToken, segments []string) {
	if len(segments) == 4 && segments[3] == "missing" {
		if r.Method != http.MethodPost {
			s.respondText(w, r, tok.Subject, http.StatusMethodNotAllowed, "Method not allowed")
			return
		}
		body, err := s.readBodyLimited(r)
		if err != nil {
			s.respondText(w, r, tok.Subject, http.StatusBadRequest, err.Error())
			return
		}
		req, err := model.DecodeVersioned[model.BatchMissingRequest](body, model.SchemaVersionV1)
		if err != nil {
			s.respondText(w, r, tok.Subject, http.StatusBadRequest, err.Error())
			return
		}
		maxDigests := s.MaxCasMissingDigests
		if maxDigests <= 0 {
			maxDigests = defaultMaxCasMissingDigests
		}
		if len(req.Digests) > maxDigests {
			s.respondText(w, r, tok.Subject, http.StatusBadRequest, fmt.Sprintf("Too many digests (%d > max %d); chunk requests client-side", len(req.Digests), maxDigests))
			return
		}
		seen := map[string]bool{}
		type digestJob struct {
			digest  string
			hexPart string
		}
		jobs := make([]digestJob, 0, len(req.Digests))
		for _, d := range req.Digests {
			if seen[d] {
				continue
			}
			seen[d] = true
			hexPart, err := model.SHA256Hex(d)
			if err != nil {
				s.respondText(w, r, tok.Subject, http.StatusBadRequest, err.Error())
				return
			}
			jobs = append(jobs, digestJob{digest: d, hexPart: hexPart})
		}

		workers := defaultCasMissingConcurrency
		if len(jobs) < workers {
			workers = len(jobs)
		}
		var (
			mu       sync.Mutex
			missing  = []string{}
			firstErr error
			wg       sync.WaitGroup
			jobCh    = make(chan digestJob, len(jobs))
		)
		for _, j := range jobs {
			jobCh <- j
		}
		close(jobCh)

		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for j := range jobCh {
					mu.Lock()
					failed := firstErr != nil
					mu.Unlock()
					if failed {
						return
					}
					exists, err := s.blobExists(blobObjectKey(j.hexPart))
					if err != nil {
						mu.Lock()
						if firstErr == nil {
							firstErr = err
						}
						mu.Unlock()
						return
					}
					if !exists {
						mu.Lock()
						missing = append(missing, j.digest)
						mu.Unlock()
						s.Metrics.CasMissingMisses.Add(1)
					} else {
						s.Metrics.CasMissingHits.Add(1)
					}
				}
			}()
		}
		wg.Wait()
		if firstErr != nil {
			s.mapError(w, r, tok.Subject, firstErr)
			return
		}
		s.Metrics.CasMissingQueries.Add(1)
		sort.Strings(missing)
		respBytes, err := model.CanonicalMarshal(model.BatchMissingResponse{
			SchemaVersion:  model.SchemaVersionV1,
			MissingDigests: missing,
		})
		if err != nil {
			s.respondText(w, r, tok.Subject, http.StatusInternalServerError, err.Error())
			return
		}
		s.respondBytes(w, r, tok.Subject, http.StatusOK, respBytes, "application/json")
		return
	}
	if len(segments) == 4 && segments[3] == "batch-put" {
		s.handleCasBatchPut(w, r, tok)
		return
	}
	if len(segments) == 4 && segments[3] == "batch-get" {
		s.handleCasBatchGet(w, r, tok)
		return
	}
	if len(segments) == 6 && segments[3] == "blobs" && segments[4] == "sha256" {
		s.handleBlob(w, r, tok, []string{segments[0], segments[1], "blobs", "sha256", segments[5]})
		return
	}
	s.respondText(w, r, tok.Subject, http.StatusNotFound, "Invalid CAS path")
}

func (s *ScopedServer) handleCasBatchPut(w http.ResponseWriter, r *http.Request, tok *ScopedToken) {
	if r.Method != http.MethodPost {
		s.respondText(w, r, tok.Subject, http.StatusMethodNotAllowed, "Method not allowed")
		return
	}
	if !tok.HasRole(RoleProducerWrite) && !tok.HasRole(RolePromoterBind) {
		s.respondText(w, r, tok.Subject, http.StatusForbidden, "Write role required")
		return
	}
	raw, err := s.readBodyLimited(r)
	if err != nil {
		s.respondText(w, r, tok.Subject, http.StatusRequestEntityTooLarge, err.Error())
		return
	}
	isGzip := strings.Contains(strings.ToLower(r.Header.Get("Content-Encoding")), "gzip")
	blobs, err := model.DecodeCASBatch(raw, isGzip, model.DefaultCASBatchMaxBlobs, model.DefaultCASBatchMaxBytes)
	if err != nil {
		s.respondText(w, r, tok.Subject, http.StatusBadRequest, err.Error())
		return
	}

	type putJob struct {
		digest string
		objKey string
		data   []byte
	}
	jobs := make([]putJob, 0, len(blobs))
	for d, data := range blobs {
		hexPart, err := model.SHA256Hex(d)
		if err != nil {
			s.respondText(w, r, tok.Subject, http.StatusBadRequest, err.Error())
			return
		}
		jobs = append(jobs, putJob{digest: d, objKey: blobObjectKey(hexPart), data: data})
	}

	if len(jobs) > 0 {
		workers := defaultCasMissingConcurrency
		if len(jobs) < workers {
			workers = len(jobs)
		}
		jobCh := make(chan putJob, len(jobs))
		for _, j := range jobs {
			jobCh <- j
		}
		close(jobCh)
		var (
			wg       sync.WaitGroup
			mu       sync.Mutex
			firstErr error
		)
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for j := range jobCh {
					mu.Lock()
					failed := firstErr != nil
					mu.Unlock()
					if failed {
						return
					}
					if err := s.Objects.PutObjectIfAbsent(j.objKey, j.data, "application/octet-stream"); err != nil {
						mu.Lock()
						if firstErr == nil {
							firstErr = err
						}
						mu.Unlock()
						return
					}
					s.markBlobExists(j.objKey)
					s.Metrics.BlobUploads.Add(1)
					s.Metrics.BlobBytesUploaded.Add(int64(len(j.data)))
				}
			}()
		}
		wg.Wait()
		if firstErr != nil {
			s.mapError(w, r, tok.Subject, firstErr)
			return
		}
	}

	s.Metrics.CasBatchPuts.Add(1)
	s.respondBytes(w, r, tok.Subject, http.StatusCreated,
		[]byte(fmt.Sprintf(`{"schemaVersion":%d,"stored":%d}`, model.SchemaVersionV1, len(jobs))),
		"application/json")
}

func (s *ScopedServer) handleCasBatchGet(w http.ResponseWriter, r *http.Request, tok *ScopedToken) {
	if r.Method != http.MethodPost {
		s.respondText(w, r, tok.Subject, http.StatusMethodNotAllowed, "Method not allowed")
		return
	}
	body, err := s.readBodyLimited(r)
	if err != nil {
		s.respondText(w, r, tok.Subject, http.StatusBadRequest, err.Error())
		return
	}
	req, err := model.DecodeVersioned[model.BatchMissingRequest](body, model.SchemaVersionV1)
	if err != nil {
		s.respondText(w, r, tok.Subject, http.StatusBadRequest, err.Error())
		return
	}
	if len(req.Digests) > model.DefaultCASBatchMaxBlobs {
		s.respondText(w, r, tok.Subject, http.StatusBadRequest, fmt.Sprintf("Too many digests in batch-get (%d > max %d)", len(req.Digests), model.DefaultCASBatchMaxBlobs))
		return
	}

	type getJob struct {
		digest string
		objKey string
	}
	seen := map[string]bool{}
	jobs := make([]getJob, 0, len(req.Digests))
	for _, d := range req.Digests {
		if seen[d] {
			continue
		}
		seen[d] = true
		hexPart, err := model.SHA256Hex(d)
		if err != nil {
			s.respondText(w, r, tok.Subject, http.StatusBadRequest, err.Error())
			return
		}
		jobs = append(jobs, getJob{digest: d, objKey: blobObjectKey(hexPart)})
	}

	found := make(map[string][]byte, len(jobs))
	if len(jobs) > 0 {
		workers := defaultCasMissingConcurrency
		if len(jobs) < workers {
			workers = len(jobs)
		}
		jobCh := make(chan getJob, len(jobs))
		for _, j := range jobs {
			jobCh <- j
		}
		close(jobCh)
		var (
			wg       sync.WaitGroup
			mu       sync.Mutex
			firstErr error
		)
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for j := range jobCh {
					mu.Lock()
					failed := firstErr != nil
					mu.Unlock()
					if failed {
						return
					}
					data, err := s.Objects.GetObject(j.objKey)
					if err != nil {
						mu.Lock()
						if firstErr == nil {
							firstErr = err
						}
						mu.Unlock()
						return
					}
					if data == nil {
						s.Metrics.BlobMisses.Add(1)
						continue
					}
					if actual := model.SHA256Bytes(data); actual != j.digest {
						mu.Lock()
						if firstErr == nil {
							firstErr = fmt.Errorf("%w: corrupted blob %s (actual %s)", model.ErrCorruptedBlob, j.digest, actual)
						}
						mu.Unlock()
						return
					}
					s.markBlobExists(j.objKey)
					s.Metrics.BlobHits.Add(1)
					s.Metrics.BlobBytesDownloaded.Add(int64(len(data)))
					mu.Lock()
					found[j.digest] = data
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
		if firstErr != nil {
			s.mapError(w, r, tok.Subject, firstErr)
			return
		}
	}

	useGzip := strings.Contains(strings.ToLower(r.Header.Get("Accept-Encoding")), "gzip")
	encoded, err := model.EncodeCASBatch(found, useGzip)
	if err != nil {
		s.respondText(w, r, tok.Subject, http.StatusInternalServerError, err.Error())
		return
	}
	s.Metrics.CasBatchGets.Add(1)
	if useGzip {
		w.Header().Set("Content-Encoding", "gzip")
	}
	s.respondBytes(w, r, tok.Subject, http.StatusOK, encoded, model.CASBatchContentType)
}
