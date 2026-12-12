package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

// StagingCacheStore reads/writes native Gradle staging cache entries matching Kotlin's layout.
type StagingCacheStore struct {
	RootDir string
}

func NewStagingCacheStore(rootDir string) *StagingCacheStore {
	return &StagingCacheStore{RootDir: rootDir}
}

func (s *StagingCacheStore) StageBytes(nativeKey string, data []byte, origin, invocationID string) (model.StagedEntryMetadata, error) {
	if err := model.RequireValidCacheKey(nativeKey); err != nil {
		return model.StagedEntryMetadata{}, err
	}
	digest := model.SHA256Bytes(data)
	meta := model.StagedEntryMetadata{
		SchemaVersion: model.SchemaVersionV1,
		NativeKey:     nativeKey,
		PayloadDigest: digest,
		SizeBytes:     int64(len(data)),
		Origin:        origin,
		InvocationID:  invocationID,
		StoredAt:      time.Now().UTC().Format(time.RFC3339Nano),
	}
	if err := writeAtomicReplace(filepath.Join(s.RootDir, "entries", nativeKey), data); err != nil {
		return model.StagedEntryMetadata{}, err
	}
	metaBytes, err := model.CanonicalMarshal(meta)
	if err != nil {
		return model.StagedEntryMetadata{}, err
	}
	if err := writeAtomicReplace(filepath.Join(s.RootDir, "meta", nativeKey+".json"), metaBytes); err != nil {
		return model.StagedEntryMetadata{}, err
	}
	return meta, nil
}

func (s *StagingCacheStore) ListEntries() ([]model.StagedEntryMetadata, error) {
	metaDir := filepath.Join(s.RootDir, "meta")
	entries, err := os.ReadDir(metaDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []model.StagedEntryMetadata
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(metaDir, e.Name()))
		if err != nil {
			continue
		}
		m, err := model.DecodeVersioned[model.StagedEntryMetadata](data, model.SchemaVersionV1)
		if err == nil {
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].NativeKey < out[j].NativeKey })
	return out, nil
}

func (s *StagingCacheStore) ReadVerified(nativeKey string) (*model.StagedEntryMetadata, []byte, error) {
	if err := model.RequireValidCacheKey(nativeKey); err != nil {
		return nil, nil, err
	}
	metaBytes, err := os.ReadFile(filepath.Join(s.RootDir, "meta", nativeKey+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	meta, err := model.DecodeVersioned[model.StagedEntryMetadata](metaBytes, model.SchemaVersionV1)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %v", model.ErrCorruptedBlob, err)
	}
	payload, err := os.ReadFile(filepath.Join(s.RootDir, "entries", nativeKey))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	actual := model.SHA256Bytes(payload)
	if actual != meta.PayloadDigest {
		return nil, nil, fmt.Errorf("%w: staged key %s digest mismatch (expected %s actual %s)", model.ErrCorruptedBlob, nativeKey, meta.PayloadDigest, actual)
	}
	return &meta, payload, nil
}
