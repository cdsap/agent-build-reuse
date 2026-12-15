package store

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

// StaticTokenProvider supplies a fixed OAuth2 bearer token.
type StaticTokenProvider struct {
	Token string
}

func (p StaticTokenProvider) AccessToken() (string, error) {
	return p.Token, nil
}

// ParseBucketURI parses a direct object-store URI (`gs://bucket[/prefix]` or `s3://bucket[/prefix]`).
func ParseBucketURI(raw string) (scheme, bucket, prefix string, err error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", "", "", fmt.Errorf("%w: invalid remote URI %q: %v", model.ErrInvalidID, raw, err)
	}
	scheme = strings.ToLower(u.Scheme)
	if scheme != "gs" && scheme != "s3" {
		return "", "", "", fmt.Errorf("%w: unsupported bucket scheme %q", model.ErrInvalidID, u.Scheme)
	}
	bucket = strings.TrimSpace(u.Host)
	if bucket == "" {
		return "", "", "", fmt.Errorf("%w: missing bucket name in %q", model.ErrInvalidID, raw)
	}
	prefix = strings.Trim(u.Path, "/")
	return scheme, bucket, prefix, nil
}

// OpenRemoteStore opens either:
//   - an HTTP/HTTPS Cloud Run agent-build-reuse-server (`http://...` or `https://...`),
//   - a serverless direct Google Cloud Storage bucket (`gs://bucket[/prefix]`), or
//   - a serverless direct Amazon S3 / R2 / MinIO bucket (`s3://bucket[/prefix]`).
func OpenRemoteStore(remoteURL, repositoryID, namespace, bearerToken, signingSecret string) (RemoteStore, error) {
	trimmed := strings.TrimSpace(remoteURL)
	lower := strings.ToLower(trimmed)
	switch {
	case strings.HasPrefix(lower, "gs://"):
		_, bucket, prefix, err := ParseBucketURI(trimmed)
		if err != nil {
			return nil, err
		}
		gcs := NewGCSObjectStore(bucket, prefix)
		if strings.TrimSpace(bearerToken) != "" {
			gcs.TokenProvider = StaticTokenProvider{Token: strings.TrimSpace(bearerToken)}
		}
		return NewObjectStoreCheckpointStore(gcs, repositoryID, namespace, signingSecret)

	case strings.HasPrefix(lower, "s3://"):
		_, bucket, prefix, err := ParseBucketURI(trimmed)
		if err != nil {
			return nil, err
		}
		s3Store, err := NewS3ObjectStoreFromEnv(bucket, prefix)
		if err != nil {
			return nil, err
		}
		return NewObjectStoreCheckpointStore(s3Store, repositoryID, namespace, signingSecret)

	default:
		return NewHttpRemoteCheckpointStore(trimmed, repositoryID, namespace, bearerToken, signingSecret)
	}
}
