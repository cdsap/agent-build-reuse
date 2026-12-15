package store

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

// S3Credentials holds static or temporary AWS/S3-compatible credentials.
type S3Credentials struct {
	AccessKeyID     string
	SecretAccessKey string
	SessionToken    string
}

// S3ObjectStore implements ObjectStore and StreamingObjectStore directly against Amazon S3
// or S3-compatible buckets (Cloudflare R2, MinIO, GCS S3 interop) using pure Go stdlib
// AWS Signature Version 4 signing (zero external dependencies).
type S3ObjectStore struct {
	Bucket         string
	Prefix         string
	Region         string
	Endpoint       string // optional custom endpoint (e.g. https://<acct>.r2.cloudflarestorage.com or http://127.0.0.1:9000)
	ForcePathStyle bool
	Credentials    S3Credentials
	Client         *http.Client
	NowFunc        func() time.Time
}

// NewS3ObjectStoreFromEnv constructs an S3ObjectStore using standard AWS environment variables:
// AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY, AWS_SESSION_TOKEN (optional),
// AWS_REGION / AWS_DEFAULT_REGION (default us-east-1), and optional AWS_ENDPOINT_URL_S3 / AWS_ENDPOINT_URL.
func NewS3ObjectStoreFromEnv(bucket, prefix string) (*S3ObjectStore, error) {
	bucket = strings.TrimSpace(bucket)
	if bucket == "" {
		return nil, fmt.Errorf("%w: S3 bucket name is required", model.ErrInvalidID)
	}
	region := strings.TrimSpace(os.Getenv("AWS_REGION"))
	if region == "" {
		region = strings.TrimSpace(os.Getenv("AWS_DEFAULT_REGION"))
	}
	if region == "" {
		region = "us-east-1"
	}
	endpoint := strings.TrimSpace(os.Getenv("AWS_ENDPOINT_URL_S3"))
	if endpoint == "" {
		endpoint = strings.TrimSpace(os.Getenv("AWS_ENDPOINT_URL"))
	}
	forcePath := endpoint != "" || strings.EqualFold(strings.TrimSpace(os.Getenv("ABR_S3_FORCE_PATH_STYLE")), "true")
	return &S3ObjectStore{
		Bucket:         bucket,
		Prefix:         strings.Trim(prefix, "/"),
		Region:         region,
		Endpoint:       strings.TrimRight(endpoint, "/"),
		ForcePathStyle: forcePath,
		Credentials: S3Credentials{
			AccessKeyID:     strings.TrimSpace(os.Getenv("AWS_ACCESS_KEY_ID")),
			SecretAccessKey: strings.TrimSpace(os.Getenv("AWS_SECRET_ACCESS_KEY")),
			SessionToken:    strings.TrimSpace(os.Getenv("AWS_SESSION_TOKEN")),
		},
		Client: &http.Client{
			Timeout:   180 * time.Second,
			Transport: newPooledTransport(),
		},
		NowFunc: time.Now,
	}, nil
}

func (s *S3ObjectStore) fullKey(key string) string {
	clean := strings.TrimLeft(key, "/")
	if s.Prefix == "" {
		return clean
	}
	return s.Prefix + "/" + clean
}

func (s *S3ObjectStore) objectURL(key string) (string, error) {
	fk := s.fullKey(key)
	encodedKey := encodeS3KeyPath(fk)
	if s.Endpoint != "" {
		if s.ForcePathStyle {
			return fmt.Sprintf("%s/%s/%s", strings.TrimRight(s.Endpoint, "/"), url.PathEscape(s.Bucket), encodedKey), nil
		}
		u, err := url.Parse(s.Endpoint)
		if err != nil {
			return "", fmt.Errorf("parse S3 endpoint: %w", err)
		}
		u.Host = s.Bucket + "." + u.Host
		u.Path = "/" + encodedKey
		return u.String(), nil
	}
	region := s.Region
	if region == "" {
		region = "us-east-1"
	}
	if s.ForcePathStyle {
		return fmt.Sprintf("https://s3.%s.amazonaws.com/%s/%s", region, url.PathEscape(s.Bucket), encodedKey), nil
	}
	return fmt.Sprintf("https://%s.s3.%s.amazonaws.com/%s", s.Bucket, region, encodedKey), nil
}

func encodeS3KeyPath(key string) string {
	parts := strings.Split(key, "/")
	for i, p := range parts {
		parts[i] = awsURIEncode(p)
	}
	return strings.Join(parts, "/")
}

func awsURIEncode(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func (s *S3ObjectStore) httpClient() *http.Client {
	if s.Client != nil {
		return s.Client
	}
	return http.DefaultClient
}

func (s *S3ObjectStore) now() time.Time {
	if s.NowFunc != nil {
		return s.NowFunc().UTC()
	}
	return time.Now().UTC()
}

// signV4 signs an HTTP request with AWS Signature Version 4.
// When Credentials.AccessKeyID is empty, the request is left unsigned (useful for public/mock endpoints).
func (s *S3ObjectStore) signV4(req *http.Request, payloadHash string) {
	if s.Credentials.AccessKeyID == "" || s.Credentials.SecretAccessKey == "" {
		return
	}
	now := s.now()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	region := s.Region
	if region == "" {
		region = "us-east-1"
	}

	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	if s.Credentials.SessionToken != "" {
		req.Header.Set("X-Amz-Security-Token", s.Credentials.SessionToken)
	}

	host := req.Host
	if host == "" {
		host = req.URL.Host
	}

	// Canonical headers: host + all x-amz-* + content-type (if present).
	headerMap := map[string]string{
		"host": strings.ToLower(strings.TrimSpace(host)),
	}
	for k, vals := range req.Header {
		lk := strings.ToLower(k)
		if strings.HasPrefix(lk, "x-amz-") || lk == "content-type" || lk == "if-none-match" {
			trimmed := make([]string, len(vals))
			for i, v := range vals {
				trimmed[i] = strings.TrimSpace(v)
			}
			headerMap[lk] = strings.Join(trimmed, ",")
		}
	}
	signedNames := make([]string, 0, len(headerMap))
	for k := range headerMap {
		signedNames = append(signedNames, k)
	}
	sort.Strings(signedNames)

	var canonHeaders strings.Builder
	for _, k := range signedNames {
		canonHeaders.WriteString(k)
		canonHeaders.WriteByte(':')
		canonHeaders.WriteString(headerMap[k])
		canonHeaders.WriteByte('\n')
	}
	signedHeaders := strings.Join(signedNames, ";")

	canonURI := req.URL.EscapedPath()
	if canonURI == "" {
		canonURI = "/"
	}
	canonQuery := canonicalizeQuery(req.URL.Query())
	canonRequest := strings.Join([]string{
		req.Method,
		canonURI,
		canonQuery,
		canonHeaders.String(),
		signedHeaders,
		payloadHash,
	}, "\n")

	crSum := sha256.Sum256([]byte(canonRequest))
	scope := fmt.Sprintf("%s/%s/s3/aws4_request", dateStamp, region)
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		scope,
		hex.EncodeToString(crSum[:]),
	}, "\n")

	kDate := hmacSHA256([]byte("AWS4"+s.Credentials.SecretAccessKey), dateStamp)
	kRegion := hmacSHA256(kDate, region)
	kService := hmacSHA256(kRegion, "s3")
	kSigning := hmacSHA256(kService, "aws4_request")
	signature := hex.EncodeToString(hmacSHA256(kSigning, stringToSign))

	authHeader := fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		s.Credentials.AccessKeyID, scope, signedHeaders, signature)
	req.Header.Set("Authorization", authHeader)
}

func canonicalizeQuery(q url.Values) string {
	if len(q) == 0 {
		return ""
	}
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		vals := append([]string(nil), q[k]...)
		sort.Strings(vals)
		for _, v := range vals {
			parts = append(parts, awsURIEncode(k)+"="+awsURIEncode(v))
		}
	}
	return strings.Join(parts, "&")
}

func hmacSHA256(key []byte, data string) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(data))
	return mac.Sum(nil)
}

func sha256HexBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (s *S3ObjectStore) doSigned(method, targetURL string, body []byte, headers map[string]string) (*http.Response, []byte, error) {
	payloadHash := sha256HexBytes(body)
	return doWithRetryContext(context.Background(), s.httpClient(), defaultRetryMaxAttempts, defaultRetryBaseDelay, defaultMaxResponseBytes, func(ctx context.Context) (*http.Request, error) {
		var rdr io.Reader
		if len(body) > 0 {
			rdr = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, targetURL, rdr)
		if err != nil {
			return nil, err
		}
		if len(body) > 0 {
			req.ContentLength = int64(len(body))
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		s.signV4(req, payloadHash)
		return req, nil
	})
}

func (s *S3ObjectStore) GetObject(key string) ([]byte, error) {
	u, err := s.objectURL(key)
	if err != nil {
		return nil, err
	}
	resp, body, err := s.doSigned(http.MethodGet, u, nil, nil)
	if err != nil {
		return nil, err
	}
	switch resp.StatusCode {
	case http.StatusOK:
		return body, nil
	case http.StatusNotFound:
		return nil, nil
	default:
		return nil, fmt.Errorf("S3 GET %s failed (%d): %s", key, resp.StatusCode, string(body))
	}
}

func (s *S3ObjectStore) ExistsObject(key string) (bool, error) {
	u, err := s.objectURL(key)
	if err != nil {
		return false, err
	}
	resp, body, err := s.doSigned(http.MethodHead, u, nil, nil)
	if err != nil {
		return false, err
	}
	switch resp.StatusCode {
	case http.StatusOK:
		return true, nil
	case http.StatusNotFound:
		return false, nil
	default:
		return false, fmt.Errorf("S3 HEAD %s failed (%d): %s", key, resp.StatusCode, string(body))
	}
}

func (s *S3ObjectStore) PutObject(key string, data []byte, contentType string) error {
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	u, err := s.objectURL(key)
	if err != nil {
		return err
	}
	resp, body, err := s.doSigned(http.MethodPut, u, data, map[string]string{
		"Content-Type": contentType,
	})
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("S3 PUT %s failed (%d): %s", key, resp.StatusCode, string(body))
	}
	return nil
}

func (s *S3ObjectStore) PutObjectIfAbsent(key string, data []byte, contentType string) error {
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	u, err := s.objectURL(key)
	if err != nil {
		return err
	}
	resp, body, err := s.doSigned(http.MethodPut, u, data, map[string]string{
		"Content-Type":  contentType,
		"If-None-Match": "*",
	})
	if err != nil {
		return err
	}
	switch resp.StatusCode {
	case http.StatusOK, http.StatusCreated, http.StatusNoContent:
		return nil
	case http.StatusPreconditionFailed, http.StatusConflict:
		// Check ETag via lightweight HEAD before downloading full object.
		headResp, _, headErr := s.doSigned(http.MethodHead, u, nil, nil)
		if headErr == nil && headResp.StatusCode == http.StatusOK {
			etag := strings.Trim(headResp.Header.Get("ETag"), "\"")
			sum := md5.Sum(data)
			if strings.EqualFold(etag, hex.EncodeToString(sum[:])) {
				return nil
			}
			// If ETag is a non-multipart 32-hex MD5 and differs, it's a definite conflict.
			if len(etag) == 32 && !strings.Contains(etag, "-") {
				return fmt.Errorf("%w: immutable S3 object %s already exists with different content", model.ErrConflict, key)
			}
		}
		existing, getErr := s.GetObject(key)
		if getErr != nil {
			return getErr
		}
		if bytes.Equal(existing, data) {
			return nil
		}
		return fmt.Errorf("%w: immutable S3 object %s already exists with different content", model.ErrConflict, key)
	default:
		return fmt.Errorf("S3 PUT(if-absent) %s failed (%d): %s", key, resp.StatusCode, string(body))
	}
}

func (s *S3ObjectStore) GetObjectStream(key string) (io.ReadCloser, int64, error) {
	u, err := s.objectURL(key)
	if err != nil {
		return nil, 0, err
	}
	var lastErr error
	for attempt := 0; attempt < defaultRetryMaxAttempts; attempt++ {
		if attempt > 0 {
			time.Sleep(defaultRetryBaseDelay << (attempt - 1))
		}
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, u, nil)
		if err != nil {
			return nil, 0, err
		}
		s.signV4(req, sha256HexBytes(nil))
		resp, err := s.httpClient().Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		if resp.StatusCode == http.StatusTooManyRequests || (resp.StatusCode >= 500 && resp.StatusCode < 600) {
			b, _ := readBounded(resp.Body, 4096)
			_ = resp.Body.Close()
			lastErr = fmt.Errorf("S3 GET stream %s transient HTTP %d: %s", key, resp.StatusCode, string(b))
			continue
		}
		switch resp.StatusCode {
		case http.StatusOK:
			return resp.Body, resp.ContentLength, nil
		case http.StatusNotFound:
			_ = resp.Body.Close()
			return nil, 0, nil
		default:
			b, _ := readBounded(resp.Body, 4096)
			_ = resp.Body.Close()
			return nil, 0, fmt.Errorf("S3 GET stream %s failed (%d): %s", key, resp.StatusCode, string(b))
		}
	}
	return nil, 0, lastErr
}

func (s *S3ObjectStore) PutObjectIfAbsentStream(key string, r io.Reader, size int64, contentType string) error {
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	u, err := s.objectURL(key)
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPut, u, r)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("If-None-Match", "*")
	if size >= 0 {
		req.ContentLength = size
	}
	s.signV4(req, "UNSIGNED-PAYLOAD")
	resp, err := s.httpClient().Do(req)
	if err != nil {
		return err
	}
	b, _ := readBounded(resp.Body, 4096)
	_ = resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK, http.StatusCreated, http.StatusNoContent:
		return nil
	case http.StatusPreconditionFailed, http.StatusConflict:
		// Content-addressed blobs already present are idempotent; callers key by SHA-256.
		return nil
	default:
		return fmt.Errorf("S3 PUT stream %s failed (%d): %s", key, resp.StatusCode, string(b))
	}
}
