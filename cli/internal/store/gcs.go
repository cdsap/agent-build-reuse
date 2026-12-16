package store

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

// ObjectStore is the minimal key/value blob backend implemented by local disk, GCS, and S3.
type ObjectStore interface {
	GetObject(key string) ([]byte, error)
	PutObject(key string, data []byte, contentType string) error
	PutObjectIfAbsent(key string, data []byte, contentType string) error
	ExistsObject(key string) (bool, error)
	// ListPrefix returns all matching keys relative to the configured root/prefix.
	ListPrefix(prefix string) ([]ObjectInfo, error)
	// DeleteObject succeeds if the object is already absent.
	DeleteObject(key string) error
}

// StreamingObjectStore extends ObjectStore with streaming reads and writes to avoid
// buffering large blobs in memory on memory-constrained servers (e.g. Cloud Run 512Mi).
type StreamingObjectStore interface {
	ObjectStore
	GetObjectStream(key string) (io.ReadCloser, int64, error)
	PutObjectIfAbsentStream(key string, r io.Reader, size int64, contentType string) error
}

// LocalObjectStore persists objects under a local filesystem directory.
type LocalObjectStore struct {
	RootDir string
}

func NewLocalObjectStore(rootDir string) *LocalObjectStore {
	return &LocalObjectStore{RootDir: rootDir}
}

func (l *LocalObjectStore) resolvePath(key string) (string, error) {
	clean := filepath.Clean(filepath.FromSlash(strings.TrimLeft(key, "/")))
	if strings.HasPrefix(clean, "..") || filepath.IsAbs(clean) {
		return "", fmt.Errorf("%w: unsafe object key %q", model.ErrInvalidID, key)
	}
	return filepath.Join(l.RootDir, clean), nil
}

func (l *LocalObjectStore) GetObject(key string) ([]byte, error) {
	p, err := l.resolvePath(key)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return b, err
}

func (l *LocalObjectStore) PutObject(key string, data []byte, _ string) error {
	p, err := l.resolvePath(key)
	if err != nil {
		return err
	}
	return writeAtomicReplace(p, data)
}

func (l *LocalObjectStore) PutObjectIfAbsent(key string, data []byte, _ string) error {
	p, err := l.resolvePath(key)
	if err != nil {
		return err
	}
	return writeImmutable(p, data, key)
}

func (l *LocalObjectStore) ExistsObject(key string) (bool, error) {
	p, err := l.resolvePath(key)
	if err != nil {
		return false, err
	}
	_, err = os.Stat(p)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func (l *LocalObjectStore) GetObjectStream(key string) (io.ReadCloser, int64, error) {
	p, err := l.resolvePath(key)
	if err != nil {
		return nil, 0, err
	}
	f, err := os.Open(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, 0, err
	}
	return f, info.Size(), nil
}

func (l *LocalObjectStore) PutObjectIfAbsentStream(key string, r io.Reader, _ int64, _ string) error {
	p, err := l.resolvePath(key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	if _, err := os.Stat(p); err == nil {
		// Content-addressed immutable check: verify byte equality streaming.
		existing, err := os.Open(p)
		if err != nil {
			return err
		}
		defer existing.Close()
		same, err := readersEqual(existing, r)
		if err != nil {
			return err
		}
		if same {
			return nil
		}
		return fmt.Errorf("%w: immutable object %s already exists with different content", model.ErrConflict, key)
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".abr-stream-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := io.Copy(tmp, r); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Link(tmpName, p); err != nil {
		_ = os.Remove(tmpName)
		if os.IsExist(err) {
			return nil
		}
		return err
	}
	_ = os.Remove(tmpName)
	return nil
}

func readersEqual(a, b io.Reader) (bool, error) {
	bufA := make([]byte, 32*1024)
	bufB := make([]byte, 32*1024)
	for {
		nA, errA := io.ReadFull(a, bufA)
		nB, errB := io.ReadFull(b, bufB)
		if nA != nB || !bytes.Equal(bufA[:nA], bufB[:nB]) {
			return false, nil
		}
		eofA := errA == io.EOF || errA == io.ErrUnexpectedEOF
		eofB := errB == io.EOF || errB == io.ErrUnexpectedEOF
		if eofA && eofB {
			return true, nil
		}
		if errA != nil && !eofA {
			return false, errA
		}
		if errB != nil && !eofB {
			return false, errB
		}
		if eofA != eofB {
			return false, nil
		}
	}
}

// TokenProvider supplies Google OAuth2 bearer tokens (Cloud Run/GCE metadata server or static env).
type TokenProvider interface {
	AccessToken() (string, error)
}

type MetadataTokenProvider struct {
	MetadataURL string
	StaticEnv   string
	Client      *http.Client

	mu          sync.Mutex
	cachedToken string
	expiresAt   time.Time
}

func NewMetadataTokenProvider() *MetadataTokenProvider {
	return &MetadataTokenProvider{
		MetadataURL: "http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token",
		StaticEnv:   "GCP_ACCESS_TOKEN",
		Client:      &http.Client{Timeout: 5 * time.Second},
	}
}

func (p *MetadataTokenProvider) AccessToken() (string, error) {
	if p.StaticEnv != "" {
		if tok := strings.TrimSpace(os.Getenv(p.StaticEnv)); tok != "" {
			return tok, nil
		}
	}
	if tok := strings.TrimSpace(os.Getenv("GOOGLE_OAUTH_ACCESS_TOKEN")); tok != "" {
		return tok, nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cachedToken != "" && time.Now().Add(60*time.Second).Before(p.expiresAt) {
		return p.cachedToken, nil
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, p.MetadataURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Metadata-Flavor", "Google")
	resp, err := p.Client.Do(req)
	if err != nil {
		return "", fmt.Errorf("failed fetching GCP metadata token (set GCP_ACCESS_TOKEN for local testing): %w", err)
	}
	defer resp.Body.Close()
	body, err := readBounded(resp.Body, 1<<20)
	if err != nil {
		return "", err
	}
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("GCP metadata token endpoint returned HTTP %d: %s", resp.StatusCode, string(body))
	}
	var parsed struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", fmt.Errorf("invalid GCP metadata token payload: %w", err)
	}
	if parsed.AccessToken == "" {
		return "", errors.New("empty access_token in GCP metadata token payload")
	}
	p.cachedToken = parsed.AccessToken
	ttl := time.Duration(parsed.ExpiresIn) * time.Second
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	p.expiresAt = time.Now().Add(ttl)
	return p.cachedToken, nil
}

// GCSObjectStore implements ObjectStore directly over the Google Cloud Storage JSON API
// using pure Go stdlib (zero external SDK dependencies).
type GCSObjectStore struct {
	Bucket         string
	Prefix         string
	BaseURL        string
	TokenProvider  TokenProvider
	Signer         BlobSigner
	Client         *http.Client
	RetryAttempts  int
	RetryBaseDelay time.Duration
}

func NewGCSObjectStore(bucket, prefix string) *GCSObjectStore {
	bucket = strings.TrimPrefix(strings.TrimSpace(bucket), "gs://")
	bucket = strings.Trim(bucket, "/")
	prefix = strings.Trim(prefix, "/")
	return &GCSObjectStore{
		Bucket:        bucket,
		Prefix:        prefix,
		BaseURL:       "https://storage.googleapis.com",
		TokenProvider: NewMetadataTokenProvider(),
		Client: &http.Client{
			Timeout:   60 * time.Second,
			Transport: newPooledTransport(),
		},
		RetryAttempts:  defaultRetryMaxAttempts,
		RetryBaseDelay: defaultRetryBaseDelay,
	}
}

func (g *GCSObjectStore) fullKey(key string) string {
	clean := strings.TrimLeft(key, "/")
	if g.Prefix == "" {
		return clean
	}
	return g.Prefix + "/" + clean
}

func (g *GCSObjectStore) GetObject(key string) ([]byte, error) {
	obj := url.PathEscape(g.fullKey(key))
	endpoint := fmt.Sprintf("%s/storage/v1/b/%s/o/%s?alt=media", strings.TrimRight(g.BaseURL, "/"), url.PathEscape(g.Bucket), obj)
	resp, body, err := g.doRequest(http.MethodGet, endpoint, nil, "")
	if err != nil {
		return nil, err
	}
	switch resp.StatusCode {
	case 200:
		return body, nil
	case 404:
		return nil, nil
	default:
		return nil, fmt.Errorf("%w: GCS GET %s failed (%d): %s", model.ErrStorage, key, resp.StatusCode, string(body))
	}
}

func (g *GCSObjectStore) GetObjectStream(key string) (io.ReadCloser, int64, error) {
	obj := url.PathEscape(g.fullKey(key))
	endpoint := fmt.Sprintf("%s/storage/v1/b/%s/o/%s?alt=media", strings.TrimRight(g.BaseURL, "/"), url.PathEscape(g.Bucket), obj)
	resp, err := g.doRequestStream(http.MethodGet, endpoint, nil, -1, "")
	if err != nil {
		return nil, 0, err
	}
	switch resp.StatusCode {
	case 200:
		return resp.Body, resp.ContentLength, nil
	case 404:
		_ = resp.Body.Close()
		return nil, 0, nil
	default:
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		return nil, 0, fmt.Errorf("%w: GCS GET %s failed (%d): %s", model.ErrStorage, key, resp.StatusCode, string(body))
	}
}

func (g *GCSObjectStore) PutObjectIfAbsentStream(key string, r io.Reader, size int64, contentType string) error {
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	q := url.Values{}
	q.Set("uploadType", "media")
	q.Set("name", g.fullKey(key))
	q.Set("ifGenerationMatch", "0")
	endpoint := fmt.Sprintf("%s/upload/storage/v1/b/%s/o?%s", strings.TrimRight(g.BaseURL, "/"), url.PathEscape(g.Bucket), q.Encode())
	resp, err := g.doRequestStream(http.MethodPost, endpoint, r, size, contentType)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	switch resp.StatusCode {
	case 200, 201:
		return nil
	case 412:
		// For content-addressed blobs verified by digest prior to upload, 412 means the exact blob already exists.
		return fmt.Errorf("%w: GCS object %s already exists", model.ErrConflict, key)
	default:
		return fmt.Errorf("%w: GCS PUT %s failed (%d): %s", model.ErrStorage, key, resp.StatusCode, string(body))
	}
}

func (g *GCSObjectStore) ExistsObject(key string) (bool, error) {
	obj := url.PathEscape(g.fullKey(key))
	endpoint := fmt.Sprintf("%s/storage/v1/b/%s/o/%s?fields=name", strings.TrimRight(g.BaseURL, "/"), url.PathEscape(g.Bucket), obj)
	resp, body, err := g.doRequest(http.MethodGet, endpoint, nil, "")
	if err != nil {
		return false, err
	}
	switch resp.StatusCode {
	case 200:
		return true, nil
	case 404:
		return false, nil
	default:
		return false, fmt.Errorf("%w: GCS HEAD %s failed (%d): %s", model.ErrStorage, key, resp.StatusCode, string(body))
	}
}

func (g *GCSObjectStore) PutObject(key string, data []byte, contentType string) error {
	return g.putInternal(key, data, contentType, false)
}

func (g *GCSObjectStore) PutObjectIfAbsent(key string, data []byte, contentType string) error {
	err := g.putInternal(key, data, contentType, true)
	if err == nil {
		return nil
	}
	if errors.Is(err, model.ErrConflict) {
		// Fast path: compare lightweight GCS md5Hash metadata before downloading full payload.
		if matched, known := g.objectMD5Matches(key, data); known {
			if matched {
				return nil
			}
			return err
		}
		existing, gerr := g.GetObject(key)
		if gerr == nil && bytes.Equal(existing, data) {
			return nil
		}
	}
	return err
}

func (g *GCSObjectStore) objectMD5Matches(key string, data []byte) (matched bool, known bool) {
	obj := url.PathEscape(g.fullKey(key))
	endpoint := fmt.Sprintf("%s/storage/v1/b/%s/o/%s?fields=md5Hash", strings.TrimRight(g.BaseURL, "/"), url.PathEscape(g.Bucket), obj)
	resp, body, err := g.doRequest(http.MethodGet, endpoint, nil, "")
	if err != nil || resp.StatusCode != 200 {
		return false, false
	}
	var meta struct {
		MD5Hash string `json:"md5Hash"`
	}
	if err := json.Unmarshal(body, &meta); err != nil || meta.MD5Hash == "" {
		return false, false
	}
	sum := md5.Sum(data)
	expected := base64.StdEncoding.EncodeToString(sum[:])
	return meta.MD5Hash == expected, true
}

func (g *GCSObjectStore) putInternal(key string, data []byte, contentType string, ifAbsent bool) error {
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	q := url.Values{}
	q.Set("uploadType", "media")
	q.Set("name", g.fullKey(key))
	if ifAbsent {
		q.Set("ifGenerationMatch", "0")
	}
	endpoint := fmt.Sprintf("%s/upload/storage/v1/b/%s/o?%s", strings.TrimRight(g.BaseURL, "/"), url.PathEscape(g.Bucket), q.Encode())
	resp, body, err := g.doRequestBytes(http.MethodPost, endpoint, data, contentType)
	if err != nil {
		return err
	}
	switch resp.StatusCode {
	case 200, 201:
		return nil
	case 412:
		return fmt.Errorf("%w: GCS object %s already exists", model.ErrConflict, key)
	default:
		return fmt.Errorf("%w: GCS PUT %s failed (%d): %s", model.ErrStorage, key, resp.StatusCode, string(body))
	}
}

func (g *GCSObjectStore) doRequestStream(method, endpoint string, body io.Reader, contentLength int64, contentType string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(context.Background(), method, endpoint, body)
	if err != nil {
		return nil, err
	}
	if contentLength >= 0 {
		req.ContentLength = contentLength
	}
	if g.TokenProvider != nil {
		tok, err := g.TokenProvider.AccessToken()
		if err != nil {
			return nil, fmt.Errorf("%w: %w", model.ErrStorage, err)
		}
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := g.Client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: GCS request failed: %w", model.ErrStorage, err)
	}
	return resp, nil
}

func (g *GCSObjectStore) doRequestBytes(method, endpoint string, payload []byte, contentType string) (*http.Response, []byte, error) {
	resp, respBody, err := doWithRetryContext(context.Background(), g.Client, g.RetryAttempts, g.RetryBaseDelay, defaultMaxResponseBytes, func(ctx context.Context) (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, method, endpoint, bytesReaderOrNil(payload))
		if err != nil {
			return nil, err
		}
		if g.TokenProvider != nil {
			tok, err := g.TokenProvider.AccessToken()
			if err != nil {
				return nil, fmt.Errorf("%w: %w", model.ErrStorage, err)
			}
			if tok != "" {
				req.Header.Set("Authorization", "Bearer "+tok)
			}
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		return req, nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("%w: GCS request failed: %w", model.ErrStorage, err)
	}
	return resp, respBody, nil
}

func (g *GCSObjectStore) doRequest(method, endpoint string, body io.Reader, contentType string) (*http.Response, []byte, error) {
	if body == nil {
		return g.doRequestBytes(method, endpoint, nil, contentType)
	}
	resp, err := g.doRequestStream(method, endpoint, body, -1, contentType)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	respBody, err := readBounded(resp.Body, defaultMaxResponseBytes)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: GCS read failed: %w", model.ErrStorage, err)
	}
	return resp, respBody, nil
}
