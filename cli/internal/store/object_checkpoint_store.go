package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/pool"
)

const defaultDirectBucketConcurrency = 16

// RemoteStore combines every store interface required by CLI capture, publish, and CI restore.
type RemoteStore interface {
	BlobStore
	ManifestStore
	CheckpointLookup
}

// ObjectStoreCheckpointStore talks directly to an ObjectStore (GCS, S3, R2, MinIO, or local disk)
// using the exact same object layout and HMAC-SHA256 signature conventions as agent-build-reuse-server,
// enabling zero-server deployments via --remote gs://bucket/prefix or --remote s3://bucket/prefix.
type ObjectStoreCheckpointStore struct {
	Objects                ObjectStore
	RepositoryID           string
	Namespace              string
	SigningSecret          string
	RequireSignedManifests bool
	Concurrency            int
	repoKey                string
}

func NewObjectStoreCheckpointStore(objects ObjectStore, repositoryID, namespace, signingSecret string) (*ObjectStoreCheckpointStore, error) {
	if objects == nil {
		return nil, fmt.Errorf("%w: object store is required", model.ErrInvalidID)
	}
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
	return &ObjectStoreCheckpointStore{
		Objects:                objects,
		RepositoryID:           repositoryID,
		Namespace:              namespace,
		SigningSecret:          signingSecret,
		RequireSignedManifests: signingSecret != "",
		Concurrency:            defaultDirectBucketConcurrency,
		repoKey:                rk,
	}, nil
}

func (s *ObjectStoreCheckpointStore) workers() int {
	if s.Concurrency > 0 {
		return s.Concurrency
	}
	return defaultDirectBucketConcurrency
}

func directBlobKey(hexPart string) string {
	return fmt.Sprintf("blobs/sha256/%s/%s", hexPart[:2], hexPart)
}

func directCheckpointKey(repoKey, ns, cpID string) string {
	return fmt.Sprintf("manifests/v%d/%s/%s/checkpoints/%s.json", model.SchemaVersionV1, repoKey, ns, cpID)
}

func directCheckpointSigKey(repoKey, ns, cpID string) string {
	return fmt.Sprintf("manifests/v%d/%s/%s/checkpoints/%s.sig", model.SchemaVersionV1, repoKey, ns, cpID)
}

func directCommitBindingKey(repoKey, ns, commitSHA string) string {
	return fmt.Sprintf("bindings/v%d/%s/%s/commits/%s.json", model.SchemaVersionV1, repoKey, ns, commitSHA)
}

func directTreeBindingKey(repoKey, ns, treeSHA string) string {
	return fmt.Sprintf("bindings/v%d/%s/%s/trees/%s.json", model.SchemaVersionV1, repoKey, ns, treeSHA)
}

func (s *ObjectStoreCheckpointStore) Put(data []byte) (model.BlobRef, error) {
	digest := model.SHA256Bytes(data)
	hexPart, err := model.SHA256Hex(digest)
	if err != nil {
		return model.BlobRef{}, err
	}
	if err := s.Objects.PutObjectIfAbsent(directBlobKey(hexPart), data, "application/octet-stream"); err != nil {
		return model.BlobRef{}, err
	}
	return model.BlobRef{Digest: digest, SizeBytes: int64(len(data))}, nil
}

func (s *ObjectStoreCheckpointStore) PutStream(r io.Reader, expectedDigest string, sizeBytes int64) (model.BlobRef, error) {
	hexPart, err := model.SHA256Hex(expectedDigest)
	if err != nil {
		return model.BlobRef{}, err
	}
	objKey := directBlobKey(hexPart)
	exists, err := s.Objects.ExistsObject(objKey)
	if err != nil {
		return model.BlobRef{}, err
	}
	if exists {
		return model.BlobRef{Digest: expectedDigest, SizeBytes: sizeBytes}, nil
	}
	if ss, ok := s.Objects.(StreamingObjectStore); ok {
		if err := ss.PutObjectIfAbsentStream(objKey, r, sizeBytes, "application/octet-stream"); err != nil {
			return model.BlobRef{}, err
		}
		return model.BlobRef{Digest: expectedDigest, SizeBytes: sizeBytes}, nil
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return model.BlobRef{}, err
	}
	actual := model.SHA256Bytes(data)
	if actual != expectedDigest {
		return model.BlobRef{}, fmt.Errorf("%w: stream digest mismatch (expected %s, got %s)", model.ErrCorruptedBlob, expectedDigest, actual)
	}
	return s.Put(data)
}

func (s *ObjectStoreCheckpointStore) Get(digest string) ([]byte, error) {
	hexPart, err := model.SHA256Hex(digest)
	if err != nil {
		return nil, err
	}
	data, err := s.Objects.GetObject(directBlobKey(hexPart))
	if err != nil || data == nil {
		return nil, err
	}
	if actual := model.SHA256Bytes(data); actual != digest {
		return nil, fmt.Errorf("%w: direct bucket blob %s failed SHA-256 check (actual %s)", model.ErrCorruptedBlob, digest, actual)
	}
	return data, nil
}

func (s *ObjectStoreCheckpointStore) GetStream(digest string) (io.ReadCloser, error) {
	hexPart, err := model.SHA256Hex(digest)
	if err != nil {
		return nil, err
	}
	if ss, ok := s.Objects.(StreamingObjectStore); ok {
		rc, _, err := ss.GetObjectStream(directBlobKey(hexPart))
		if err != nil || rc == nil {
			return nil, err
		}
		return &verifyingReadCloser{
			rc:             rc,
			h:              sha256.New(),
			expectedDigest: digest,
		}, nil
	}
	data, err := s.Get(digest)
	if err != nil || data == nil {
		return nil, err
	}
	return io.NopCloser(strings.NewReader(string(data))), nil
}

type verifyingReadCloser struct {
	rc io.ReadCloser
	h  interface {
		io.Writer
		Sum([]byte) []byte
	}
	expectedDigest string
	verified       bool
}

func (v *verifyingReadCloser) Read(p []byte) (int, error) {
	n, err := v.rc.Read(p)
	if n > 0 {
		_, _ = v.h.Write(p[:n])
	}
	if err == io.EOF && !v.verified {
		v.verified = true
		actual := "sha256:" + hex.EncodeToString(v.h.Sum(nil))
		if actual != v.expectedDigest {
			return n, fmt.Errorf("%w: streamed blob %s failed SHA-256 check (actual %s)", model.ErrCorruptedBlob, v.expectedDigest, actual)
		}
	}
	return n, err
}

func (v *verifyingReadCloser) Close() error {
	return v.rc.Close()
}

func (s *ObjectStoreCheckpointStore) Exists(digest string) (bool, error) {
	hexPart, err := model.SHA256Hex(digest)
	if err != nil {
		return false, err
	}
	return s.Objects.ExistsObject(directBlobKey(hexPart))
}

func (s *ObjectStoreCheckpointStore) FindMissing(digests []string) (map[string]bool, error) {
	if len(digests) == 0 {
		return map[string]bool{}, nil
	}
	uniq := make([]string, 0, len(digests))
	seen := make(map[string]bool, len(digests))
	for _, d := range digests {
		if !seen[d] {
			seen[d] = true
			uniq = append(uniq, d)
		}
	}
	missing := make(map[string]bool)
	var mu sync.Mutex
	err := pool.ForEach(context.Background(), s.workers(), uniq, func(_ context.Context, _ int, d string) error {
		exists, err := s.Exists(d)
		if err != nil {
			return err
		}
		if !exists {
			mu.Lock()
			missing[d] = true
			mu.Unlock()
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return missing, nil
}

func (s *ObjectStoreCheckpointStore) PublishCheckpoint(cp model.Checkpoint) (string, error) {
	if cp.SchemaVersion == 0 {
		cp.SchemaVersion = model.SchemaVersionV1
	}
	if cp.SchemaVersion != model.SchemaVersionV1 {
		return "", fmt.Errorf("%w: %d", model.ErrUnsupportedVer, cp.SchemaVersion)
	}
	if cp.RepositoryID != s.RepositoryID || cp.Namespace != s.Namespace {
		return "", fmt.Errorf("%w: checkpoint scope %s/%s does not match store %s/%s", model.ErrInvalidID, cp.RepositoryID, cp.Namespace, s.RepositoryID, s.Namespace)
	}
	if err := model.RequireValidID("checkpointId", cp.CheckpointID); err != nil {
		return "", err
	}
	if cp.SelectedInvocationIDs == nil {
		cp.SelectedInvocationIDs = []string{}
	}
	if cp.RequestedTaskCoverage == nil {
		cp.RequestedTaskCoverage = []string{}
	}
	if cp.CacheEntries == nil {
		cp.CacheEntries = []model.CacheEntry{}
	}
	if cp.StateArtifacts == nil {
		cp.StateArtifacts = []model.StateArtifact{}
	}
	if cp.SourceState.ExternalInputKeys == nil {
		cp.SourceState.ExternalInputKeys = []string{}
	}

	// Complete-before-publish check: verify every referenced blob exists concurrently.
	if len(cp.StateArtifacts) > 0 {
		digests := make([]string, 0, len(cp.StateArtifacts))
		for _, art := range cp.StateArtifacts {
			digests = append(digests, art.BlobDigest)
		}
		missingMap, err := s.FindMissing(digests)
		if err != nil {
			return "", err
		}
		if len(missingMap) > 0 {
			missing := make([]string, 0, len(missingMap))
			for d := range missingMap {
				missing = append(missing, d)
			}
			sort.Strings(missing)
			return "", fmt.Errorf("%w: missing referenced blobs before publish: %s", model.ErrConflict, strings.Join(missing, ","))
		}
	}

	canonical, err := model.CanonicalMarshal(cp)
	if err != nil {
		return "", err
	}
	cpKey := directCheckpointKey(s.repoKey, s.Namespace, cp.CheckpointID)
	if err := s.Objects.PutObjectIfAbsent(cpKey, canonical, "application/json"); err != nil {
		return "", err
	}
	if s.SigningSecret != "" {
		sig := model.SignManifest(s.SigningSecret, cp.RepositoryID, cp.Namespace, canonical)
		if sig == "" {
			return "", fmt.Errorf("cannot sign checkpoint with provided key (use ed25519-priv: private key or HMAC secret)")
		}
		sigKey := directCheckpointSigKey(s.repoKey, s.Namespace, cp.CheckpointID)
		if err := s.Objects.PutObject(sigKey, []byte(sig), "text/plain"); err != nil {
			return "", err
		}
	}
	return model.SHA256Bytes(canonical), nil
}

func (s *ObjectStoreCheckpointStore) ReadCheckpoint(repositoryID, namespace, checkpointID string) (*model.Checkpoint, error) {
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
	raw, err := s.Objects.GetObject(directCheckpointKey(rk, namespace, checkpointID))
	if err != nil || raw == nil {
		return nil, err
	}
	if s.SigningSecret != "" || s.RequireSignedManifests {
		sigBytes, err := s.Objects.GetObject(directCheckpointSigKey(rk, namespace, checkpointID))
		if err != nil {
			return nil, err
		}
		sig := strings.TrimSpace(string(sigBytes))
		if sig == "" || !model.VerifyManifest(s.SigningSecret, repositoryID, namespace, raw, sig) {
			return nil, fmt.Errorf("%w: checkpoint %s failed manifest signature verification", model.ErrCorruptedBlob, checkpointID)
		}
	}
	cp, err := model.DecodeVersioned[model.Checkpoint](raw, model.SchemaVersionV1)
	if err != nil {
		return nil, err
	}
	return &cp, nil
}

func (s *ObjectStoreCheckpointStore) CheckpointDigest(repositoryID, namespace, checkpointID string) (string, error) {
	rk, err := model.RepoKey(repositoryID)
	if err != nil {
		return "", err
	}
	raw, err := s.Objects.GetObject(directCheckpointKey(rk, namespace, checkpointID))
	if err != nil || raw == nil {
		return "", err
	}
	return model.SHA256Bytes(raw), nil
}

func (s *ObjectStoreCheckpointStore) BindCommit(binding model.CommitBinding, expectedPreviousRevision *int64) (model.CommitBinding, error) {
	if binding.SchemaVersion == 0 {
		binding.SchemaVersion = model.SchemaVersionV1
	}
	if binding.SchemaVersion != model.SchemaVersionV1 {
		return model.CommitBinding{}, fmt.Errorf("%w: %d", model.ErrUnsupportedVer, binding.SchemaVersion)
	}
	rk, err := model.RepoKey(binding.RepositoryID)
	if err != nil {
		return model.CommitBinding{}, err
	}
	if err := model.RequireValidNamespace(binding.Namespace); err != nil {
		return model.CommitBinding{}, err
	}
	if err := model.RequireValidGitObjectID("commitSha", binding.CommitSHA); err != nil {
		return model.CommitBinding{}, err
	}
	if err := model.RequireValidGitObjectID("treeSha", binding.TreeSHA); err != nil {
		return model.CommitBinding{}, err
	}
	if err := model.RequireValidID("checkpointId", binding.CheckpointID); err != nil {
		return model.CommitBinding{}, err
	}

	cKey := directCommitBindingKey(rk, binding.Namespace, binding.CommitSHA)
	tKey := directTreeBindingKey(rk, binding.Namespace, binding.TreeSHA)

	existingRaw, err := s.Objects.GetObject(cKey)
	if err != nil {
		return model.CommitBinding{}, err
	}
	if existingRaw != nil {
		existing, err := model.DecodeVersioned[model.CommitBinding](existingRaw, model.SchemaVersionV1)
		if err != nil {
			return model.CommitBinding{}, err
		}
		if expectedPreviousRevision == nil {
			if existing.CheckpointID == binding.CheckpointID && existing.TreeSHA == binding.TreeSHA {
				return existing, nil
			}
			return model.CommitBinding{}, fmt.Errorf("%w: commit %s already bound at revision %d to %s", model.ErrConflict, binding.CommitSHA, existing.Revision, existing.CheckpointID)
		}
		if *expectedPreviousRevision != existing.Revision {
			return model.CommitBinding{}, fmt.Errorf("%w: expected revision %d, actual %d", model.ErrConflict, *expectedPreviousRevision, existing.Revision)
		}
		binding.Revision = existing.Revision + 1
	} else {
		if expectedPreviousRevision != nil {
			return model.CommitBinding{}, fmt.Errorf("%w: expected revision %d but no binding exists", model.ErrConflict, *expectedPreviousRevision)
		}
		if binding.Revision <= 0 {
			binding.Revision = 1
		}
	}

	canonical, err := model.CanonicalMarshal(binding)
	if err != nil {
		return model.CommitBinding{}, err
	}
	if err := s.Objects.PutObject(cKey, canonical, "application/json"); err != nil {
		return model.CommitBinding{}, err
	}
	if err := s.Objects.PutObject(tKey, canonical, "application/json"); err != nil {
		return model.CommitBinding{}, err
	}
	return binding, nil
}

func (s *ObjectStoreCheckpointStore) FindByCommit(repositoryID, namespace, commitSHA string) (*model.CommitBinding, error) {
	rk, err := model.RepoKey(repositoryID)
	if err != nil {
		return nil, err
	}
	if err := model.RequireValidNamespace(namespace); err != nil {
		return nil, err
	}
	if err := model.RequireValidGitObjectID("commitSha", commitSHA); err != nil {
		return nil, err
	}
	raw, err := s.Objects.GetObject(directCommitBindingKey(rk, namespace, commitSHA))
	if err != nil || raw == nil {
		return nil, err
	}
	b, err := model.DecodeVersioned[model.CommitBinding](raw, model.SchemaVersionV1)
	if err != nil {
		return nil, err
	}
	return &b, nil
}

func (s *ObjectStoreCheckpointStore) FindByTree(repositoryID, namespace, treeSHA string) (*model.CommitBinding, error) {
	rk, err := model.RepoKey(repositoryID)
	if err != nil {
		return nil, err
	}
	if err := model.RequireValidNamespace(namespace); err != nil {
		return nil, err
	}
	if err := model.RequireValidGitObjectID("treeSha", treeSHA); err != nil {
		return nil, err
	}
	raw, err := s.Objects.GetObject(directTreeBindingKey(rk, namespace, treeSHA))
	if err != nil || raw == nil {
		return nil, err
	}
	b, err := model.DecodeVersioned[model.CommitBinding](raw, model.SchemaVersionV1)
	if err != nil {
		return nil, err
	}
	return &b, nil
}
