package store

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

const (
	DefaultCasMissingChunkSize        = 1000
	defaultCasChunkConcurrency        = 4
	DefaultDirectUploadThresholdBytes = 4 * 1024 * 1024 // 4 MiB (well below Cloud Run's 32 MiB HTTP/1.1 cap)
)

// HttpRemoteCheckpointStore talks to ScopedHttpCheckpointServer over HTTP/2 with
// scoped bearer auth, SHA-256 verification, chunked batched CAS queries, bounded retries,
// and HMAC-SHA256 signatures.
type HttpRemoteCheckpointStore struct {
	BaseURL                    string
	RepositoryID               string
	Namespace                  string
	BearerToken                string
	SigningSecret              string
	RequireSignedManifests     bool
	Client                     *http.Client
	RetryAttempts              int
	RetryBaseDelay             time.Duration
	CasMissingChunkSize        int
	DirectUploadThresholdBytes int64
	repoKey                    string
}

func NewHttpRemoteCheckpointStore(baseURL, repositoryID, namespace, bearerToken, signingSecret string) (*HttpRemoteCheckpointStore, error) {
	if namespace == "" {
		namespace = "default"
	}
	if err := model.RequireValidNamespace(namespace); err != nil {
		return nil, err
	}
	rk, err := model.RepoKey(repositoryID)
	if err != nil {
		return nil, err
	}
	return &HttpRemoteCheckpointStore{
		BaseURL:                strings.TrimRight(baseURL, "/"),
		RepositoryID:           repositoryID,
		Namespace:              namespace,
		BearerToken:            bearerToken,
		SigningSecret:          signingSecret,
		RequireSignedManifests: signingSecret != "",
		Client: &http.Client{
			Timeout:   180 * time.Second,
			Transport: newPooledTransport(),
			// Strip Authorization header when following cross-host redirects (e.g. 307 to GCS V4 Signed URL)
			// so scoped ABR bearer tokens or GitHub OIDC JWTs are never leaked to third-party hosts.
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 5 {
					return fmt.Errorf("stopped after 5 redirects")
				}
				if len(via) > 0 && req.URL.Host != via[0].URL.Host {
					req.Header.Del("Authorization")
				}
				return nil
			},
		},
		RetryAttempts:              defaultRetryMaxAttempts,
		RetryBaseDelay:             defaultRetryBaseDelay,
		CasMissingChunkSize:        DefaultCasMissingChunkSize,
		DirectUploadThresholdBytes: DefaultDirectUploadThresholdBytes,
		repoKey:                    rk,
	}, nil
}

func newPooledTransport() *http.Transport {
	base, ok := http.DefaultTransport.(*http.Transport)
	if ok {
		tr := base.Clone()
		tr.MaxIdleConns = 128
		tr.MaxIdleConnsPerHost = 64
		tr.MaxConnsPerHost = 64
		tr.ForceAttemptHTTP2 = true
		return tr
	}
	return &http.Transport{
		MaxIdleConns:        128,
		MaxIdleConnsPerHost: 64,
		MaxConnsPerHost:     64,
		ForceAttemptHTTP2:   true,
	}
}

type directUploadURLResponse struct {
	Exists    bool   `json:"exists"`
	UploadURL string `json:"uploadUrl"`
	Method    string `json:"method"`
}

// negotiateDirectUpload asks the server for a short-lived GCS V4 Signed PUT URL so large
// blobs (>= DirectUploadThresholdBytes) stream directly to GCS and bypass proxy limits
// such as Cloud Run's 32 MiB HTTP/1.1 request body cap.
// Returns (resp, supported, err). When supported is false (404/501), caller falls back to PUT.
func (r *HttpRemoteCheckpointStore) negotiateDirectUpload(hexPart string) (directUploadURLResponse, bool, error) {
	endpoint := fmt.Sprintf("%s/v1/repos/%s/%s/blobs/sha256/%s/upload-url", r.BaseURL, r.repoKey, r.Namespace, hexPart)
	resp, body, err := r.doReplayable(http.MethodPost, endpoint, nil, nil)
	if err != nil {
		return directUploadURLResponse{}, false, err
	}
	switch resp.StatusCode {
	case 200:
		var parsed directUploadURLResponse
		if err := json.Unmarshal(body, &parsed); err != nil {
			return directUploadURLResponse{}, false, fmt.Errorf("%w: invalid upload-url response: %w", model.ErrStorage, err)
		}
		return parsed, true, nil
	case 401, 403:
		return directUploadURLResponse{}, false, fmt.Errorf("%w: blob upload-url (%d): %s", model.ErrUnauthorized, resp.StatusCode, string(body))
	case 404, 405, 501:
		return directUploadURLResponse{}, false, nil
	default:
		return directUploadURLResponse{}, false, fmt.Errorf("%w: blob upload-url (%d): %s", model.ErrStorage, resp.StatusCode, string(body))
	}
}

func (r *HttpRemoteCheckpointStore) Put(data []byte) (model.BlobRef, error) {
	digest := model.SHA256Bytes(data)
	hexPart, err := model.SHA256Hex(digest)
	if err != nil {
		return model.BlobRef{}, err
	}
	if r.DirectUploadThresholdBytes > 0 && int64(len(data)) >= r.DirectUploadThresholdBytes {
		info, supported, err := r.negotiateDirectUpload(hexPart)
		if err != nil {
			return model.BlobRef{}, err
		}
		if supported {
			if info.Exists {
				return model.BlobRef{Digest: digest, SizeBytes: int64(len(data))}, nil
			}
			if info.UploadURL != "" {
				method := info.Method
				if method == "" {
					method = http.MethodPut
				}
				// Upload directly to GCS signed URL WITHOUT attaching ABR Authorization header.
				resp, body, err := doWithRetry(r.Client, r.RetryAttempts, r.RetryBaseDelay, func() (*http.Request, error) {
					req, reqErr := http.NewRequest(method, info.UploadURL, bytesReaderOrNil(data))
					if reqErr != nil {
						return nil, reqErr
					}
					req.Header.Set("Content-Type", "application/octet-stream")
					return req, nil
				})
				if err != nil {
					return model.BlobRef{}, fmt.Errorf("%w: direct signed blob PUT failed: %w", model.ErrStorage, err)
				}
				switch resp.StatusCode {
				case 200, 201, 204:
					return model.BlobRef{Digest: digest, SizeBytes: int64(len(data))}, nil
				default:
					return model.BlobRef{}, fmt.Errorf("%w: direct signed blob PUT (%d): %s", model.ErrStorage, resp.StatusCode, string(body))
				}
			}
		}
	}
	url := fmt.Sprintf("%s/v1/repos/%s/%s/blobs/sha256/%s", r.BaseURL, r.repoKey, r.Namespace, hexPart)
	resp, body, err := r.doReplayable(http.MethodPut, url, data, map[string]string{
		"Content-Type": "application/octet-stream",
		"X-ABR-Digest": digest,
	})
	if err != nil {
		return model.BlobRef{}, err
	}
	switch resp.StatusCode {
	case 200, 201, 204:
		return model.BlobRef{Digest: digest, SizeBytes: int64(len(data))}, nil
	case 401, 403:
		return model.BlobRef{}, fmt.Errorf("%w: blob PUT (%d): %s", model.ErrUnauthorized, resp.StatusCode, string(body))
	case 409:
		return model.BlobRef{}, fmt.Errorf("%w: blob PUT (%d): %s", model.ErrConflict, resp.StatusCode, string(body))
	default:
		return model.BlobRef{}, fmt.Errorf("%w: blob PUT (%d): %s", model.ErrStorage, resp.StatusCode, string(body))
	}
}

func (r *HttpRemoteCheckpointStore) PutStream(rd io.Reader, expectedDigest string, sizeBytes int64) (model.BlobRef, error) {
	hexPart, err := model.SHA256Hex(expectedDigest)
	if err != nil {
		return model.BlobRef{}, err
	}
	if r.DirectUploadThresholdBytes > 0 && sizeBytes >= r.DirectUploadThresholdBytes {
		info, supported, err := r.negotiateDirectUpload(hexPart)
		if err != nil {
			return model.BlobRef{}, err
		}
		if supported {
			if info.Exists {
				return model.BlobRef{Digest: expectedDigest, SizeBytes: sizeBytes}, nil
			}
			if info.UploadURL != "" {
				method := info.Method
				if method == "" {
					method = http.MethodPut
				}
				req, reqErr := http.NewRequest(method, info.UploadURL, rd)
				if reqErr != nil {
					return model.BlobRef{}, reqErr
				}
				if sizeBytes >= 0 {
					req.ContentLength = sizeBytes
				}
				req.Header.Set("Content-Type", "application/octet-stream")
				resp, body, err := r.do(req)
				if err != nil {
					return model.BlobRef{}, err
				}
				switch resp.StatusCode {
				case 200, 201, 204:
					return model.BlobRef{Digest: expectedDigest, SizeBytes: sizeBytes}, nil
				default:
					return model.BlobRef{}, fmt.Errorf("%w: direct signed blob PUT (%d): %s", model.ErrStorage, resp.StatusCode, string(body))
				}
			}
		}
	}
	url := fmt.Sprintf("%s/v1/repos/%s/%s/blobs/sha256/%s", r.BaseURL, r.repoKey, r.Namespace, hexPart)
	req, err := r.newRequest(http.MethodPut, url, rd)
	if err != nil {
		return model.BlobRef{}, err
	}
	if sizeBytes >= 0 {
		req.ContentLength = sizeBytes
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("X-ABR-Digest", expectedDigest)

	resp, body, err := r.do(req)
	if err != nil {
		return model.BlobRef{}, err
	}
	switch resp.StatusCode {
	case 200, 201, 204:
		return model.BlobRef{Digest: expectedDigest, SizeBytes: sizeBytes}, nil
	case 401, 403:
		return model.BlobRef{}, fmt.Errorf("%w: blob PUT (%d): %s", model.ErrUnauthorized, resp.StatusCode, string(body))
	case 409:
		return model.BlobRef{}, fmt.Errorf("%w: blob PUT (%d): %s", model.ErrConflict, resp.StatusCode, string(body))
	default:
		return model.BlobRef{}, fmt.Errorf("%w: blob PUT (%d): %s", model.ErrStorage, resp.StatusCode, string(body))
	}
}

func (r *HttpRemoteCheckpointStore) GetStream(digest string) (io.ReadCloser, error) {
	hexPart, err := model.SHA256Hex(digest)
	if err != nil {
		return nil, err
	}
	url := fmt.Sprintf("%s/v1/repos/%s/%s/blobs/sha256/%s", r.BaseURL, r.repoKey, r.Namespace, hexPart)
	req, err := r.newRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := r.Client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: remote checkpoint store unreachable: %w", model.ErrStorage, err)
	}
	switch resp.StatusCode {
	case 200:
		return resp.Body, nil
	case 404:
		_ = resp.Body.Close()
		return nil, nil
	case 401, 403:
		_ = resp.Body.Close()
		return nil, fmt.Errorf("%w: blob GET (%d)", model.ErrUnauthorized, resp.StatusCode)
	case 422:
		_ = resp.Body.Close()
		return nil, fmt.Errorf("%w: remote reported corrupted blob %s", model.ErrCorruptedBlob, digest)
	default:
		_ = resp.Body.Close()
		return nil, fmt.Errorf("%w: blob GET (%d)", model.ErrStorage, resp.StatusCode)
	}
}

func (r *HttpRemoteCheckpointStore) Get(digest string) ([]byte, error) {
	hexPart, err := model.SHA256Hex(digest)
	if err != nil {
		return nil, err
	}
	url := fmt.Sprintf("%s/v1/repos/%s/%s/blobs/sha256/%s", r.BaseURL, r.repoKey, r.Namespace, hexPart)
	resp, body, err := r.doReplayable(http.MethodGet, url, nil, nil)
	if err != nil {
		return nil, err
	}
	switch resp.StatusCode {
	case 200:
		actual := model.SHA256Bytes(body)
		if actual != digest {
			return nil, fmt.Errorf("%w: downloaded blob %s failed integrity check (actual %s)", model.ErrCorruptedBlob, digest, actual)
		}
		return body, nil
	case 404:
		return nil, nil
	case 401, 403:
		return nil, fmt.Errorf("%w: blob GET (%d)", model.ErrUnauthorized, resp.StatusCode)
	case 422:
		return nil, fmt.Errorf("%w: remote reported corrupted blob %s", model.ErrCorruptedBlob, digest)
	default:
		return nil, fmt.Errorf("%w: blob GET (%d)", model.ErrStorage, resp.StatusCode)
	}
}

func (r *HttpRemoteCheckpointStore) Exists(digest string) (bool, error) {
	hexPart, err := model.SHA256Hex(digest)
	if err != nil {
		return false, err
	}
	url := fmt.Sprintf("%s/v1/repos/%s/%s/blobs/sha256/%s", r.BaseURL, r.repoKey, r.Namespace, hexPart)
	resp, _, err := r.doReplayable(http.MethodHead, url, nil, nil)
	if err != nil {
		return false, err
	}
	switch resp.StatusCode {
	case 200:
		return true, nil
	case 404:
		return false, nil
	case 401, 403:
		return false, fmt.Errorf("%w: blob HEAD (%d)", model.ErrUnauthorized, resp.StatusCode)
	default:
		return false, fmt.Errorf("%w: blob HEAD (%d)", model.ErrStorage, resp.StatusCode)
	}
}

func (r *HttpRemoteCheckpointStore) FindMissing(digests []string) (map[string]bool, error) {
	seen := make(map[string]struct{}, len(digests))
	unique := make([]string, 0, len(digests))
	for _, d := range digests {
		if err := model.RequireValidSHA256(d); err != nil {
			return nil, err
		}
		if _, ok := seen[d]; !ok {
			seen[d] = struct{}{}
			unique = append(unique, d)
		}
	}
	if len(unique) == 0 {
		return map[string]bool{}, nil
	}
	sort.Strings(unique)

	chunkSize := r.CasMissingChunkSize
	if chunkSize <= 0 {
		chunkSize = DefaultCasMissingChunkSize
	}
	if len(unique) <= chunkSize {
		return r.findMissingChunk(unique)
	}

	var chunks [][]string
	for i := 0; i < len(unique); i += chunkSize {
		end := i + chunkSize
		if end > len(unique) {
			end = len(unique)
		}
		chunks = append(chunks, unique[i:end])
	}

	workers := defaultCasChunkConcurrency
	if len(chunks) < workers {
		workers = len(chunks)
	}
	jobCh := make(chan []string, len(chunks))
	for _, ch := range chunks {
		jobCh <- ch
	}
	close(jobCh)

	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		merged   = make(map[string]bool)
		firstErr error
	)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for ch := range jobCh {
				mu.Lock()
				failed := firstErr != nil
				mu.Unlock()
				if failed {
					return
				}
				part, err := r.findMissingChunk(ch)
				mu.Lock()
				if err != nil {
					if firstErr == nil {
						firstErr = err
					}
				} else {
					for d := range part {
						merged[d] = true
					}
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	return merged, nil
}

func (r *HttpRemoteCheckpointStore) findMissingChunk(unique []string) (map[string]bool, error) {
	payload, err := model.CanonicalMarshal(model.BatchMissingRequest{
		SchemaVersion: model.SchemaVersionV1,
		Digests:       unique,
	})
	if err != nil {
		return nil, err
	}
	url := fmt.Sprintf("%s/v1/repos/%s/%s/cas/missing", r.BaseURL, r.repoKey, r.Namespace)
	resp, body, err := r.doReplayable(http.MethodPost, url, payload, map[string]string{
		"Content-Type": "application/json",
	})
	if err != nil {
		return nil, err
	}
	switch resp.StatusCode {
	case 200:
		parsed, err := model.DecodeVersioned[model.BatchMissingResponse](body, model.SchemaVersionV1)
		if err != nil {
			return nil, err
		}
		out := make(map[string]bool, len(parsed.MissingDigests))
		for _, m := range parsed.MissingDigests {
			out[m] = true
		}
		return out, nil
	case 401, 403:
		return nil, fmt.Errorf("%w: CAS missing (%d): %s", model.ErrUnauthorized, resp.StatusCode, string(body))
	default:
		return nil, fmt.Errorf("%w: CAS missing (%d): %s", model.ErrStorage, resp.StatusCode, string(body))
	}
}

// PutBatch uploads a batch of content-addressed blobs in one gzip-compressed HTTP request.
func (r *HttpRemoteCheckpointStore) PutBatch(blobs map[string][]byte) error {
	if len(blobs) == 0 {
		return nil
	}
	encoded, err := model.EncodeCASBatch(blobs, true)
	if err != nil {
		return err
	}
	url := fmt.Sprintf("%s/v1/repos/%s/%s/cas/batch-put", r.BaseURL, r.repoKey, r.Namespace)
	resp, body, err := r.doReplayable(http.MethodPost, url, encoded, map[string]string{
		"Content-Type":     model.CASBatchContentType,
		"Content-Encoding": "gzip",
	})
	if err != nil {
		return err
	}
	switch resp.StatusCode {
	case 200, 201, 204:
		return nil
	case 401, 403:
		return fmt.Errorf("%w: CAS batch-put (%d): %s", model.ErrUnauthorized, resp.StatusCode, string(body))
	case 409:
		return fmt.Errorf("%w: CAS batch-put (%d): %s", model.ErrConflict, resp.StatusCode, string(body))
	default:
		return fmt.Errorf("%w: CAS batch-put (%d): %s", model.ErrStorage, resp.StatusCode, string(body))
	}
}

// GetBatch downloads a batch of content-addressed blobs in one gzip-compressed HTTP request,
// verifying every blob's SHA-256 digest on decode. Missing digests are omitted from the result map.
func (r *HttpRemoteCheckpointStore) GetBatch(digests []string) (map[string][]byte, error) {
	if len(digests) == 0 {
		return map[string][]byte{}, nil
	}
	seen := make(map[string]struct{}, len(digests))
	unique := make([]string, 0, len(digests))
	for _, d := range digests {
		if err := model.RequireValidSHA256(d); err != nil {
			return nil, err
		}
		if _, ok := seen[d]; !ok {
			seen[d] = struct{}{}
			unique = append(unique, d)
		}
	}
	sort.Strings(unique)
	payload, err := model.CanonicalMarshal(model.BatchMissingRequest{
		SchemaVersion: model.SchemaVersionV1,
		Digests:       unique,
	})
	if err != nil {
		return nil, err
	}
	url := fmt.Sprintf("%s/v1/repos/%s/%s/cas/batch-get", r.BaseURL, r.repoKey, r.Namespace)
	resp, body, err := r.doReplayable(http.MethodPost, url, payload, map[string]string{
		"Content-Type":    "application/json",
		"Accept-Encoding": "gzip",
	})
	if err != nil {
		return nil, err
	}
	switch resp.StatusCode {
	case 200:
		// Note: Go's net/http Transport disables auto-decompression whenever Accept-Encoding
		// is explicitly set, so we decompress cleanly based on Content-Encoding header.
		isGzip := strings.Contains(strings.ToLower(resp.Header.Get("Content-Encoding")), "gzip")
		return model.DecodeCASBatch(body, isGzip, model.DefaultCASBatchMaxBlobs, model.DefaultCASBatchMaxBytes)
	case 401, 403:
		return nil, fmt.Errorf("%w: CAS batch-get (%d): %s", model.ErrUnauthorized, resp.StatusCode, string(body))
	case 422:
		return nil, fmt.Errorf("%w: remote reported corrupted blob in batch-get: %s", model.ErrCorruptedBlob, string(body))
	default:
		return nil, fmt.Errorf("%w: CAS batch-get (%d): %s", model.ErrStorage, resp.StatusCode, string(body))
	}
}

func (r *HttpRemoteCheckpointStore) PublishCheckpoint(cp model.Checkpoint) (string, error) {
	if cp.SchemaVersion == 0 {
		cp.SchemaVersion = model.SchemaVersionV1
	}
	rk, err := model.RepoKey(cp.RepositoryID)
	if err != nil {
		return "", err
	}
	if err := model.RequireValidNamespace(cp.Namespace); err != nil {
		return "", err
	}
	if err := model.RequireValidID("checkpointId", cp.CheckpointID); err != nil {
		return "", err
	}
	payload, err := model.CanonicalMarshal(cp)
	if err != nil {
		return "", err
	}
	digest := model.SHA256Bytes(payload)
	url := fmt.Sprintf("%s/v1/repos/%s/%s/checkpoints/%s", r.BaseURL, rk, cp.Namespace, cp.CheckpointID)
	headers := map[string]string{"Content-Type": "application/json"}
	if r.SigningSecret != "" {
		headers[model.SignatureHeader] = model.SignManifest(r.SigningSecret, cp.RepositoryID, cp.Namespace, payload)
	}
	resp, body, err := r.doReplayable(http.MethodPut, url, payload, headers)
	if err != nil {
		return "", err
	}
	switch resp.StatusCode {
	case 200, 201:
		return digest, nil
	case 401, 403:
		return "", fmt.Errorf("%w: checkpoint publish (%d): %s", model.ErrUnauthorized, resp.StatusCode, string(body))
	case 409:
		return "", fmt.Errorf("%w: checkpoint %s: %s", model.ErrConflict, cp.CheckpointID, string(body))
	case 412:
		return "", fmt.Errorf("%w: missing blobs: %s", model.ErrIncomplete, string(body))
	default:
		return "", fmt.Errorf("%w: checkpoint publish (%d): %s", model.ErrStorage, resp.StatusCode, string(body))
	}
}

func (r *HttpRemoteCheckpointStore) ReadCheckpoint(repositoryID, namespace, checkpointID string) (*model.Checkpoint, error) {
	rk, err := model.RepoKey(repositoryID)
	if err != nil {
		return nil, err
	}
	if err := model.RequireValidNamespace(namespace); err != nil {
		return nil, err
	}
	if err := model.RequireValidID("checkpointId", checkpointID); err != nil {
		return nil, err
	}
	url := fmt.Sprintf("%s/v1/repos/%s/%s/checkpoints/%s", r.BaseURL, rk, namespace, checkpointID)
	resp, body, err := r.doReplayable(http.MethodGet, url, nil, nil)
	if err != nil {
		return nil, err
	}
	switch resp.StatusCode {
	case 200:
		if r.RequireSignedManifests {
			sig := resp.Header.Get(model.SignatureHeader)
			if r.SigningSecret == "" || !model.VerifyManifest(r.SigningSecret, repositoryID, namespace, body, sig) {
				return nil, fmt.Errorf("%w: invalid or missing manifest signature for %s", model.ErrUntrusted, checkpointID)
			}
		}
		cp, err := model.DecodeVersioned[model.Checkpoint](body, model.SchemaVersionV1)
		if err != nil {
			return nil, err
		}
		if cp.RepositoryID != repositoryID || cp.Namespace != namespace || cp.CheckpointID != checkpointID {
			return nil, fmt.Errorf("%w: checkpoint repository/namespace/id mismatch", model.ErrUntrusted)
		}
		return &cp, nil
	case 404:
		return nil, nil
	case 401, 403:
		return nil, fmt.Errorf("%w: checkpoint read (%d)", model.ErrUnauthorized, resp.StatusCode)
	default:
		return nil, fmt.Errorf("%w: checkpoint read (%d)", model.ErrStorage, resp.StatusCode)
	}
}

func (r *HttpRemoteCheckpointStore) CheckpointDigest(repositoryID, namespace, checkpointID string) (string, error) {
	cp, err := r.ReadCheckpoint(repositoryID, namespace, checkpointID)
	if err != nil || cp == nil {
		return "", err
	}
	return model.ManifestDigest(*cp)
}

func (r *HttpRemoteCheckpointStore) BindCommit(binding model.CommitBinding, expectedPreviousRevision *int64) (model.CommitBinding, error) {
	if binding.SchemaVersion == 0 {
		binding.SchemaVersion = model.SchemaVersionV1
	}
	rk, err := model.RepoKey(binding.RepositoryID)
	if err != nil {
		return model.CommitBinding{}, err
	}
	payload, err := model.CanonicalMarshal(binding)
	if err != nil {
		return model.CommitBinding{}, err
	}
	url := fmt.Sprintf("%s/v1/repos/%s/%s/bindings/commits/%s", r.BaseURL, rk, binding.Namespace, binding.CommitSHA)
	headers := map[string]string{"Content-Type": "application/json"}
	if expectedPreviousRevision != nil {
		headers["If-Match"] = strconv.FormatInt(*expectedPreviousRevision, 10)
	} else {
		headers["If-None-Match"] = "*"
	}
	resp, body, err := r.doReplayable(http.MethodPut, url, payload, headers)
	if err != nil {
		return model.CommitBinding{}, err
	}
	switch resp.StatusCode {
	case 200, 201:
		return binding, nil
	case 401, 403:
		return model.CommitBinding{}, fmt.Errorf("%w: bind commit (%d): %s", model.ErrUnauthorized, resp.StatusCode, string(body))
	case 409:
		return model.CommitBinding{}, fmt.Errorf("%w: bind commit: %s", model.ErrConflict, string(body))
	case 412:
		return model.CommitBinding{}, fmt.Errorf("%w: bind precondition failed: %s", model.ErrIncomplete, string(body))
	default:
		return model.CommitBinding{}, fmt.Errorf("%w: bind commit (%d): %s", model.ErrStorage, resp.StatusCode, string(body))
	}
}

func (r *HttpRemoteCheckpointStore) FindByCommit(repositoryID, namespace, commitSHA string) (*model.CommitBinding, error) {
	rk, err := model.RepoKey(repositoryID)
	if err != nil {
		return nil, err
	}
	if err := model.RequireValidGitObjectID("commitSha", commitSHA); err != nil {
		return nil, err
	}
	url := fmt.Sprintf("%s/v1/repos/%s/%s/bindings/commits/%s", r.BaseURL, rk, namespace, commitSHA)
	return r.fetchBinding(url)
}

func (r *HttpRemoteCheckpointStore) FindByTree(repositoryID, namespace, treeSHA string) (*model.CommitBinding, error) {
	rk, err := model.RepoKey(repositoryID)
	if err != nil {
		return nil, err
	}
	if err := model.RequireValidGitObjectID("treeSha", treeSHA); err != nil {
		return nil, err
	}
	url := fmt.Sprintf("%s/v1/repos/%s/%s/bindings/trees/%s", r.BaseURL, rk, namespace, treeSHA)
	return r.fetchBinding(url)
}

func (r *HttpRemoteCheckpointStore) fetchBinding(url string) (*model.CommitBinding, error) {
	resp, body, err := r.doReplayable(http.MethodGet, url, nil, nil)
	if err != nil {
		return nil, err
	}
	switch resp.StatusCode {
	case 200:
		b, err := model.DecodeVersioned[model.CommitBinding](body, model.SchemaVersionV1)
		if err != nil {
			return nil, err
		}
		return &b, nil
	case 404:
		return nil, nil
	case 401, 403:
		return nil, fmt.Errorf("%w: binding lookup (%d)", model.ErrUnauthorized, resp.StatusCode)
	default:
		return nil, fmt.Errorf("%w: binding lookup (%d)", model.ErrStorage, resp.StatusCode)
	}
}

func (r *HttpRemoteCheckpointStore) newRequest(method, url string, body io.Reader) (*http.Request, error) {
	return r.newRequestWithContext(context.Background(), method, url, body)
}

func (r *HttpRemoteCheckpointStore) newRequestWithContext(ctx context.Context, method, url string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return nil, err
	}
	if r.BearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+r.BearerToken)
	}
	return req, nil
}

func (r *HttpRemoteCheckpointStore) doReplayable(method, url string, payload []byte, headers map[string]string) (*http.Response, []byte, error) {
	resp, body, err := doWithRetryContext(context.Background(), r.Client, r.RetryAttempts, r.RetryBaseDelay, defaultMaxResponseBytes, func(ctx context.Context) (*http.Request, error) {
		req, err := r.newRequestWithContext(ctx, method, url, bytesReaderOrNil(payload))
		if err != nil {
			return nil, err
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		return req, nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("%w: remote checkpoint store unreachable: %w", model.ErrStorage, err)
	}
	return resp, body, nil
}

func (r *HttpRemoteCheckpointStore) do(req *http.Request) (*http.Response, []byte, error) {
	resp, err := r.Client.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: remote checkpoint store unreachable: %w", model.ErrStorage, err)
	}
	defer resp.Body.Close()
	body, err := readBounded(resp.Body, defaultMaxResponseBytes)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: failed reading response: %w", model.ErrStorage, err)
	}
	return resp, body, nil
}
