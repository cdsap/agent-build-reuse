package store

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

// SignedURLObjectStore is an optional ObjectStore extension allowing ScopedServer to
// offload bulk blob downloads directly to GCS via short-lived V4 Signed URL redirects.
type SignedURLObjectStore interface {
	ObjectStore
	ObjectSize(key string) (int64, bool, error)
	SignedDownloadURL(key string, expires time.Duration) (string, error)
}

// SignedUploadURLObjectStore is an optional ObjectStore extension allowing ScopedServer
// to mint short-lived V4 Signed PUT URLs so large producer uploads bypass proxy request
// body limits (e.g. Cloud Run's 32 MiB HTTP/1.1 cap) and stream directly to GCS.
type SignedUploadURLObjectStore interface {
	SignedURLObjectStore
	SignedUploadURL(key string, expires time.Duration) (string, error)
}

// BlobSigner signs canonical V4 string-to-sign bytes using RSASSA-PKCS1-v1_5 + SHA-256.
type BlobSigner interface {
	ServiceAccountEmail() string
	SignBytes(payload []byte) ([]byte, error)
}

// RSAPrivateKeyBlobSigner signs locally with an RSA private key (used in tests or key-based envs).
type RSAPrivateKeyBlobSigner struct {
	Email string
	Key   *rsa.PrivateKey
}

func (s *RSAPrivateKeyBlobSigner) ServiceAccountEmail() string { return s.Email }

func (s *RSAPrivateKeyBlobSigner) SignBytes(payload []byte) ([]byte, error) {
	sum := sha256.Sum256(payload)
	return rsa.SignPKCS1v15(rand.Reader, s.Key, crypto.SHA256, sum[:])
}

// IAMCredentialsBlobSigner signs via the GCP IAM Credentials API (:signBlob) using the
// Cloud Run metadata service account token (zero static JSON service account keys).
type IAMCredentialsBlobSigner struct {
	Email         string
	TokenProvider TokenProvider
	BaseURL       string
	Client        *http.Client
}

func NewIAMCredentialsBlobSigner(email string, tp TokenProvider) *IAMCredentialsBlobSigner {
	return &IAMCredentialsBlobSigner{
		Email:         strings.TrimSpace(email),
		TokenProvider: tp,
		BaseURL:       "https://iamcredentials.googleapis.com",
		Client:        &http.Client{Timeout: 10 * time.Second},
	}
}

func (s *IAMCredentialsBlobSigner) ServiceAccountEmail() string { return s.Email }

func (s *IAMCredentialsBlobSigner) SignBytes(payload []byte) ([]byte, error) {
	if s.Email == "" {
		return nil, fmt.Errorf("IAMCredentialsBlobSigner requires a non-empty service account email")
	}
	tok, err := s.TokenProvider.AccessToken()
	if err != nil {
		return nil, err
	}
	reqBody, err := json.Marshal(map[string]string{
		"payload": base64.StdEncoding.EncodeToString(payload),
	})
	if err != nil {
		return nil, err
	}
	endpoint := fmt.Sprintf("%s/v1/projects/-/serviceAccounts/%s:signBlob",
		strings.TrimRight(s.BaseURL, "/"), url.PathEscape(s.Email))
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(reqBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")

	resp, err := s.Client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: IAM signBlob failed: %w", model.ErrStorage, err)
	}
	defer resp.Body.Close()
	body, err := readBounded(resp.Body, 1<<20)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("%w: IAM signBlob returned HTTP %d: %s", model.ErrStorage, resp.StatusCode, string(body))
	}
	var parsed struct {
		SignedBlob string `json:"signedBlob"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil || parsed.SignedBlob == "" {
		return nil, fmt.Errorf("invalid IAM signBlob response")
	}
	return base64.StdEncoding.DecodeString(parsed.SignedBlob)
}

// BuildGCSV4SignedURL generates a standard Google Cloud Storage V4 Signed URL (GOOG4-RSA-SHA256)
// using pure Go stdlib.
func BuildGCSV4SignedURL(signer BlobSigner, bucket, objectName, method string, expires time.Duration, now time.Time) (string, error) {
	if signer == nil {
		return "", fmt.Errorf("blob signer not configured")
	}
	if expires <= 0 {
		expires = 5 * time.Minute
	}
	if expires > 7*24*time.Hour {
		expires = 7 * 24 * time.Hour
	}
	now = now.UTC()
	dateStamp := now.Format("20060102")
	amzDate := now.Format("20060102T150405Z")
	credScope := dateStamp + "/auto/storage/goog4_request"
	credential := signer.ServiceAccountEmail() + "/" + credScope
	expiresSec := strconv.FormatInt(int64(expires.Seconds()), 10)

	// Encode each path segment preserving '/' separators per GCS V4 spec.
	segs := strings.Split(strings.TrimLeft(objectName, "/"), "/")
	for i, seg := range segs {
		segs[i] = gcsURIEscape(seg)
	}
	canonicalURI := "/" + gcsURIEscape(bucket) + "/" + strings.Join(segs, "/")

	// Canonical query parameters MUST be sorted lexicographically by parameter name.
	qPairs := [][2]string{
		{"X-Goog-Algorithm", "GOOG4-RSA-SHA256"},
		{"X-Goog-Credential", credential},
		{"X-Goog-Date", amzDate},
		{"X-Goog-Expires", expiresSec},
		{"X-Goog-SignedHeaders", "host"},
	}
	qParts := make([]string, len(qPairs))
	for i, kv := range qPairs {
		qParts[i] = gcsURIEscape(kv[0]) + "=" + gcsURIEscape(kv[1])
	}
	canonicalQuery := strings.Join(qParts, "&")
	canonicalHeaders := "host:storage.googleapis.com\n"
	signedHeaders := "host"
	canonicalRequest := strings.Join([]string{
		method,
		canonicalURI,
		canonicalQuery,
		canonicalHeaders,
		signedHeaders,
		"UNSIGNED-PAYLOAD",
	}, "\n")

	crHash := sha256.Sum256([]byte(canonicalRequest))
	stringToSign := strings.Join([]string{
		"GOOG4-RSA-SHA256",
		amzDate,
		credScope,
		hex.EncodeToString(crHash[:]),
	}, "\n")

	sigBytes, err := signer.SignBytes([]byte(stringToSign))
	if err != nil {
		return "", err
	}
	sigHex := hex.EncodeToString(sigBytes)
	return fmt.Sprintf("https://storage.googleapis.com%s?%s&X-Goog-Signature=%s", canonicalURI, canonicalQuery, sigHex), nil
}

func gcsURIEscape(s string) string {
	// RFC 3986 unreserved characters: ALPHA / DIGIT / "-" / "." / "_" / "~"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '.' || c == '_' || c == '~' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// ObjectSize returns the size in bytes and existence of key in GCS via lightweight JSON metadata query.
func (g *GCSObjectStore) ObjectSize(key string) (int64, bool, error) {
	obj := url.PathEscape(g.fullKey(key))
	endpoint := fmt.Sprintf("%s/storage/v1/b/%s/o/%s?fields=size", strings.TrimRight(g.BaseURL, "/"), url.PathEscape(g.Bucket), obj)
	resp, body, err := g.doRequest(http.MethodGet, endpoint, nil, "")
	if err != nil {
		return 0, false, err
	}
	switch resp.StatusCode {
	case 200:
		var meta struct {
			Size string `json:"size"`
		}
		if err := json.Unmarshal(body, &meta); err != nil {
			return 0, false, err
		}
		sz, err := strconv.ParseInt(meta.Size, 10, 64)
		if err != nil {
			return 0, false, err
		}
		return sz, true, nil
	case 404:
		return 0, false, nil
	default:
		return 0, false, fmt.Errorf("%w: GCS metadata %s failed (%d): %s", model.ErrStorage, key, resp.StatusCode, string(body))
	}
}

// SignedDownloadURL mints a short-lived GCS V4 Signed GET URL for key when Signer is configured.
func (g *GCSObjectStore) SignedDownloadURL(key string, expires time.Duration) (string, error) {
	if g.Signer == nil {
		return "", fmt.Errorf("GCS signer not configured")
	}
	return BuildGCSV4SignedURL(g.Signer, g.Bucket, g.fullKey(key), http.MethodGet, expires, time.Now())
}

// SignedUploadURL mints a short-lived GCS V4 Signed PUT URL for key when Signer is configured.
func (g *GCSObjectStore) SignedUploadURL(key string, expires time.Duration) (string, error) {
	if g.Signer == nil {
		return "", fmt.Errorf("GCS signer not configured")
	}
	return BuildGCSV4SignedURL(g.Signer, g.Bucket, g.fullKey(key), http.MethodPut, expires, time.Now())
}
