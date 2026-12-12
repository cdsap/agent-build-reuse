package store

import (
	"bytes"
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

// ObjectStore is the minimal key/value blob backend implemented by both local disk and GCS.
type ObjectStore interface {
	GetObject(key string) ([]byte, error)
	PutObject(key string, data []byte, contentType string) error
	PutObjectIfAbsent(key string, data []byte, contentType string) error
	ExistsObject(key string) (bool, error)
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
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cachedToken != "" && time.Now().Add(60*time.Second).Before(p.expiresAt) {
		return p.cachedToken, nil
	}
	req, err := http.NewRequest(http.MethodGet, p.MetadataURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Metadata-Flavor", "Google")
	resp, err := p.Client.Do(req)
	if err != nil {
		return "", fmt.Errorf("failed fetching GCP metadata token (set GCP_ACCESS_TOKEN for local testing): %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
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
	if err := json.Unmarshal(body, &parsed); err != nil || parsed.AccessToken == "" {
		return "", fmt.Errorf("invalid GCP metadata token payload: %v", err)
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
	Bucket        string
	Prefix        string
	BaseURL       string
	TokenProvider TokenProvider
	Client        *http.Client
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
		existing, gerr := g.GetObject(key)
		if gerr == nil && bytes.Equal(existing, data) {
			return nil
		}
	}
	return err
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
	resp, body, err := g.doRequest(http.MethodPost, endpoint, bytes.NewReader(data), contentType)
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

func (g *GCSObjectStore) doRequest(method, endpoint string, body io.Reader, contentType string) (*http.Response, []byte, error) {
	req, err := http.NewRequest(method, endpoint, body)
	if err != nil {
		return nil, nil, err
	}
	if g.TokenProvider != nil {
		tok, err := g.TokenProvider.AccessToken()
		if err != nil {
			return nil, nil, fmt.Errorf("%w: %v", model.ErrStorage, err)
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
		return nil, nil, fmt.Errorf("%w: GCS request failed: %v", model.ErrStorage, err)
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: GCS read failed: %v", model.ErrStorage, err)
	}
	return resp, respBody, nil
}
