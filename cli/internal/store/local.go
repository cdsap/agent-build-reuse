package store

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

// Shared interfaces matching Kotlin BlobStore / ManifestStore / CheckpointLookup.

type BlobStore interface {
	Put(data []byte) (model.BlobRef, error)
	Get(digest string) ([]byte, error)
	Exists(digest string) (bool, error)
}

type BatchBlobPresenceStore interface {
	BlobStore
	FindMissing(digests []string) (map[string]bool, error)
}

type ManifestStore interface {
	PublishCheckpoint(cp model.Checkpoint) (string, error)
	ReadCheckpoint(repositoryID, namespace, checkpointID string) (*model.Checkpoint, error)
	CheckpointDigest(repositoryID, namespace, checkpointID string) (string, error)
	BindCommit(binding model.CommitBinding, expectedPreviousRevision *int64) (model.CommitBinding, error)
}

type CheckpointLookup interface {
	FindByCommit(repositoryID, namespace, commitSHA string) (*model.CommitBinding, error)
	FindByTree(repositoryID, namespace, treeSHA string) (*model.CommitBinding, error)
}

// LocalFileStore mirrors Kotlin core's LocalFileStore directory layout byte-for-byte.

type LocalFileStore struct {
	RootDir string
	mu      sync.Mutex
}

func NewLocalFileStore(rootDir string) *LocalFileStore {
	return &LocalFileStore{RootDir: rootDir}
}

func (s *LocalFileStore) BlobPath(digest string) (string, error) {
	hexPart, err := model.SHA256Hex(digest)
	if err != nil {
		return "", err
	}
	return filepath.Join(s.RootDir, "blobs", "sha256", hexPart[:2], hexPart), nil
}

func (s *LocalFileStore) Put(data []byte) (model.BlobRef, error) {
	digest := model.SHA256Bytes(data)
	target, err := s.BlobPath(digest)
	if err != nil {
		return model.BlobRef{}, err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return model.BlobRef{}, err
	}
	if _, err := os.Stat(target); err == nil {
		existingDigest, _, err := model.SHA256File(target)
		if err != nil {
			return model.BlobRef{}, err
		}
		if existingDigest != digest {
			return model.BlobRef{}, fmt.Errorf("%w: existing blob at %s has digest %s (expected %s)", model.ErrCorruptedBlob, target, existingDigest, digest)
		}
		return model.BlobRef{Digest: digest, SizeBytes: int64(len(data))}, nil
	}
	if err := writeImmutable(target, data, "blob "+digest); err != nil {
		return model.BlobRef{}, err
	}
	return model.BlobRef{Digest: digest, SizeBytes: int64(len(data))}, nil
}

func (s *LocalFileStore) Get(digest string) ([]byte, error) {
	target, err := s.BlobPath(digest)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(target)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	actual := model.SHA256Bytes(data)
	if actual != digest {
		return nil, fmt.Errorf("%w: blob %s failed integrity check (actual %s)", model.ErrCorruptedBlob, digest, actual)
	}
	return data, nil
}

func (s *LocalFileStore) Exists(digest string) (bool, error) {
	target, err := s.BlobPath(digest)
	if err != nil {
		return false, err
	}
	_, err = os.Stat(target)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func (s *LocalFileStore) checkpointPath(repositoryID, namespace, checkpointID string) (string, error) {
	repoKey, err := model.RepoKey(repositoryID)
	if err != nil {
		return "", err
	}
	if err := model.RequireValidNamespace(namespace); err != nil {
		return "", err
	}
	if err := model.RequireValidID("checkpointId", checkpointID); err != nil {
		return "", err
	}
	return filepath.Join(s.RootDir, "manifests", fmt.Sprintf("v%d", model.SchemaVersionV1), repoKey, namespace, "checkpoints", checkpointID+".json"), nil
}

func (s *LocalFileStore) commitBindingPath(repositoryID, namespace, commitSHA string) (string, error) {
	repoKey, err := model.RepoKey(repositoryID)
	if err != nil {
		return "", err
	}
	if err := model.RequireValidNamespace(namespace); err != nil {
		return "", err
	}
	if err := model.RequireValidGitObjectID("commitSha", commitSHA); err != nil {
		return "", err
	}
	return filepath.Join(s.RootDir, "bindings", fmt.Sprintf("v%d", model.SchemaVersionV1), repoKey, namespace, "commits", commitSHA+".json"), nil
}

func (s *LocalFileStore) treeBindingPath(repositoryID, namespace, treeSHA string) (string, error) {
	repoKey, err := model.RepoKey(repositoryID)
	if err != nil {
		return "", err
	}
	if err := model.RequireValidNamespace(namespace); err != nil {
		return "", err
	}
	if err := model.RequireValidGitObjectID("treeSha", treeSHA); err != nil {
		return "", err
	}
	return filepath.Join(s.RootDir, "bindings", fmt.Sprintf("v%d", model.SchemaVersionV1), repoKey, namespace, "trees", treeSHA+".json"), nil
}

func (s *LocalFileStore) PublishCheckpoint(cp model.Checkpoint) (string, error) {
	if cp.SchemaVersion == 0 {
		cp.SchemaVersion = model.SchemaVersionV1
	}
	if cp.SchemaVersion != model.SchemaVersionV1 {
		return "", fmt.Errorf("%w: %d", model.ErrUnsupportedVer, cp.SchemaVersion)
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
	target, err := s.checkpointPath(cp.RepositoryID, cp.Namespace, cp.CheckpointID)
	if err != nil {
		return "", err
	}
	canonical, err := model.CanonicalMarshal(cp)
	if err != nil {
		return "", err
	}
	digest := model.SHA256Bytes(canonical)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return "", err
	}
	if err := writeImmutable(target, canonical, "checkpoint "+cp.CheckpointID); err != nil {
		return "", err
	}
	return digest, nil
}

func (s *LocalFileStore) ReadCheckpoint(repositoryID, namespace, checkpointID string) (*model.Checkpoint, error) {
	target, err := s.checkpointPath(repositoryID, namespace, checkpointID)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(target)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	cp, err := model.DecodeVersioned[model.Checkpoint](data, model.SchemaVersionV1)
	if err != nil {
		return nil, err
	}
	return &cp, nil
}

func (s *LocalFileStore) CheckpointDigest(repositoryID, namespace, checkpointID string) (string, error) {
	cp, err := s.ReadCheckpoint(repositoryID, namespace, checkpointID)
	if err != nil || cp == nil {
		return "", err
	}
	return model.ManifestDigest(*cp)
}

func (s *LocalFileStore) BindCommit(binding model.CommitBinding, expectedPreviousRevision *int64) (model.CommitBinding, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if binding.SchemaVersion == 0 {
		binding.SchemaVersion = model.SchemaVersionV1
	}
	commitPath, err := s.commitBindingPath(binding.RepositoryID, binding.Namespace, binding.CommitSHA)
	if err != nil {
		return model.CommitBinding{}, err
	}
	treePath, err := s.treeBindingPath(binding.RepositoryID, binding.Namespace, binding.TreeSHA)
	if err != nil {
		return model.CommitBinding{}, err
	}

	if existingBytes, err := os.ReadFile(commitPath); err == nil {
		existing, decErr := model.DecodeVersioned[model.CommitBinding](existingBytes, model.SchemaVersionV1)
		if decErr == nil {
			if existing.CheckpointID == binding.CheckpointID && existing.CheckpointDigest == binding.CheckpointDigest && existing.TreeSHA == binding.TreeSHA {
				return existing, nil
			}
			if expectedPreviousRevision == nil || *expectedPreviousRevision != existing.Revision {
				return model.CommitBinding{}, fmt.Errorf("%w: commit %s already bound at revision %d", model.ErrConflict, binding.CommitSHA, existing.Revision)
			}
			binding.Revision = existing.Revision + 1
		}
	}

	payload, err := model.CanonicalMarshal(binding)
	if err != nil {
		return model.CommitBinding{}, err
	}
	if err := writeAtomicReplace(commitPath, payload); err != nil {
		return model.CommitBinding{}, err
	}
	if err := writeAtomicReplace(treePath, payload); err != nil {
		return model.CommitBinding{}, err
	}
	return binding, nil
}

func (s *LocalFileStore) FindByCommit(repositoryID, namespace, commitSHA string) (*model.CommitBinding, error) {
	p, err := s.commitBindingPath(repositoryID, namespace, commitSHA)
	if err != nil {
		return nil, err
	}
	return readBindingFile(p)
}

func (s *LocalFileStore) FindByTree(repositoryID, namespace, treeSHA string) (*model.CommitBinding, error) {
	p, err := s.treeBindingPath(repositoryID, namespace, treeSHA)
	if err != nil {
		return nil, err
	}
	return readBindingFile(p)
}

func readBindingFile(path string) (*model.CommitBinding, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	b, err := model.DecodeVersioned[model.CommitBinding](data, model.SchemaVersionV1)
	if err != nil {
		return nil, err
	}
	return &b, nil
}

// FileSessionStore stores sessions under `.agent-build-reuse/sessions/<sessionId>.json`.

type FileSessionStore struct {
	BaseDir string
}

func NewFileSessionStore(baseDir string) *FileSessionStore {
	_ = os.MkdirAll(baseDir, 0o755)
	return &FileSessionStore{BaseDir: baseDir}
}

func (s *FileSessionStore) SaveSession(sess model.AgentSession) error {
	if err := os.MkdirAll(s.BaseDir, 0o755); err != nil {
		return err
	}
	data, err := model.CanonicalMarshal(sess)
	if err != nil {
		return err
	}
	return writeAtomicReplace(filepath.Join(s.BaseDir, sess.SessionID+".json"), data)
}

func (s *FileSessionStore) LoadSession(sessionID string) (*model.AgentSession, error) {
	data, err := os.ReadFile(filepath.Join(s.BaseDir, sessionID+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var sess model.AgentSession
	if err := json.Unmarshal(data, &sess); err != nil {
		return nil, err
	}
	return &sess, nil
}

func (s *FileSessionStore) ListSessions() ([]model.AgentSession, error) {
	entries, err := os.ReadDir(s.BaseDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []model.AgentSession
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(s.BaseDir, e.Name()))
		if err != nil {
			continue
		}
		var sess model.AgentSession
		if json.Unmarshal(data, &sess) == nil {
			out = append(out, sess)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt < out[j].CreatedAt })
	return out, nil
}

func (s *FileSessionStore) LatestSession(repoID string) (*model.AgentSession, error) {
	sessions, err := s.ListSessions()
	if err != nil {
		return nil, err
	}
	var latest *model.AgentSession
	for i := range sessions {
		if sessions[i].RepositoryID == repoID {
			cp := sessions[i]
			latest = &cp
		}
	}
	return latest, nil
}

// FileInvocationJournalStore mirrors Kotlin core's FileInvocationJournalStore layout.

type FileInvocationJournalStore struct {
	JournalRoot string
}

func NewFileInvocationJournalStore(journalRoot string) *FileInvocationJournalStore {
	return &FileInvocationJournalStore{JournalRoot: journalRoot}
}

func (j *FileInvocationJournalStore) SessionDir(sessionID string) (string, error) {
	if err := model.RequireValidID("sessionId", sessionID); err != nil {
		return "", err
	}
	return filepath.Join(j.JournalRoot, "sessions", sessionID), nil
}

func (j *FileInvocationJournalStore) NextSequence(sessionID string) (int64, error) {
	sDir, err := j.SessionDir(sessionID)
	if err != nil {
		return 0, err
	}
	invDir := filepath.Join(sDir, "invocations")
	entries, err := os.ReadDir(invDir)
	if errors.Is(err, os.ErrNotExist) {
		return 1, nil
	}
	if err != nil {
		return 0, err
	}
	var maxSeq int64
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		prefix, _, ok := strings.Cut(e.Name(), "-")
		if !ok {
			continue
		}
		if seq, err := strconv.ParseInt(prefix, 10, 64); err == nil && seq > maxSeq {
			maxSeq = seq
		}
	}
	return maxSeq + 1, nil
}

func (j *FileInvocationJournalStore) WriteActiveInvocation(ptr model.ActiveInvocationPointer) error {
	sDir, err := j.SessionDir(ptr.SessionID)
	if err != nil {
		return err
	}
	data, err := model.CanonicalMarshal(ptr)
	if err != nil {
		return err
	}
	return writeAtomicReplace(filepath.Join(sDir, "active-invocation.json"), data)
}

func (j *FileInvocationJournalStore) ClearActiveInvocation(sessionID string) error {
	sDir, err := j.SessionDir(sessionID)
	if err != nil {
		return err
	}
	err = os.Remove(filepath.Join(sDir, "active-invocation.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (j *FileInvocationJournalStore) ReadTaskJournal(sessionID, invocationID string) (*model.TaskJournalRecord, error) {
	sDir, err := j.SessionDir(sessionID)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(sDir, "tasks", invocationID+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rec, err := model.DecodeVersioned[model.TaskJournalRecord](data, model.SchemaVersionV1)
	if err != nil {
		return nil, err
	}
	return &rec, nil
}

func (j *FileInvocationJournalStore) SaveInvocation(rec model.InvocationRecord) error {
	if rec.SchemaVersion == 0 {
		rec.SchemaVersion = model.SchemaVersionV1
	}
	if rec.Invocation.SchemaVersion == 0 {
		rec.Invocation.SchemaVersion = model.SchemaVersionV1
	}
	if rec.Tasks == nil {
		rec.Tasks = []model.TaskExecution{}
	}
	if rec.Invocation.RequestedTasks == nil {
		rec.Invocation.RequestedTasks = []string{}
	}
	if rec.Invocation.RedactedArguments == nil {
		rec.Invocation.RedactedArguments = []string{}
	}
	if rec.Invocation.Toolchain.PluginVersions == nil {
		rec.Invocation.Toolchain.PluginVersions = map[string]string{}
	}
	sDir, err := j.SessionDir(rec.Invocation.SessionID)
	if err != nil {
		return err
	}
	data, err := model.CanonicalMarshal(rec)
	if err != nil {
		return err
	}
	name := fmt.Sprintf("%06d-%s.json", rec.Invocation.Sequence, rec.Invocation.InvocationID)
	return writeAtomicReplace(filepath.Join(sDir, "invocations", name), data)
}

func (j *FileInvocationJournalStore) ListInvocations(sessionID string) ([]model.InvocationRecord, error) {
	sDir, err := j.SessionDir(sessionID)
	if err != nil {
		return nil, err
	}
	invDir := filepath.Join(sDir, "invocations")
	entries, err := os.ReadDir(invDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []model.InvocationRecord
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(invDir, e.Name()))
		if err != nil {
			return nil, err
		}
		rec, err := model.DecodeVersioned[model.InvocationRecord](data, model.SchemaVersionV1)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Invocation.Sequence < out[j].Invocation.Sequence })
	return out, nil
}

func (j *FileInvocationJournalStore) ReadCacheEvents(sessionID, invocationID string) ([]model.CacheServiceEvent, error) {
	sDir, err := j.SessionDir(sessionID)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(sDir, "cache-events")
	var files []string
	if invocationID != "" {
		p := filepath.Join(dir, invocationID+".jsonl")
		if _, err := os.Stat(p); err == nil {
			files = append(files, p)
		}
	} else {
		entries, err := os.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".jsonl") {
				files = append(files, filepath.Join(dir, e.Name()))
			}
		}
		sort.Strings(files)
	}
	var out []model.CacheServiceEvent
	for _, f := range files {
		evts, err := readJSONL[model.CacheServiceEvent](f)
		if err != nil {
			return nil, err
		}
		out = append(out, evts...)
	}
	return out, nil
}

func (j *FileInvocationJournalStore) ReadKeyObservations(sessionID string) ([]model.TaskKeyObservation, error) {
	sDir, err := j.SessionDir(sessionID)
	if err != nil {
		return nil, err
	}
	p := filepath.Join(sDir, "key-observations.jsonl")
	if _, err := os.Stat(p); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return readJSONL[model.TaskKeyObservation](p)
}

func (j *FileInvocationJournalStore) AppendKeyObservation(sessionID string, obs model.TaskKeyObservation) error {
	sDir, err := j.SessionDir(sessionID)
	if err != nil {
		return err
	}
	if obs.SchemaVersion == 0 {
		obs.SchemaVersion = model.SchemaVersionV1
	}
	line, err := model.CanonicalMarshal(obs)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(sDir, 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(sDir, "key-observations.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(line, '\n'))
	return err
}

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

// Helpers

func readJSONL[T any](path string) ([]T, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []T
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 10*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		item, err := model.DecodeVersioned[T]([]byte(line), model.SchemaVersionV1)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, scanner.Err()
}

func writeAtomicReplace(target string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(target), ".tmp-*.part")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, target)
}

func writeImmutable(target string, data []byte, desc string) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(target), ".tmp-*.part")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if existing, err := os.ReadFile(target); err == nil {
		if bytes.Equal(existing, data) {
			return nil
		}
		return fmt.Errorf("%w: immutable %s already exists with different content", model.ErrConflict, desc)
	}
	if err := os.Link(tmpName, target); err != nil {
		if existing, rerr := os.ReadFile(target); rerr == nil {
			if bytes.Equal(existing, data) {
				return nil
			}
			return fmt.Errorf("%w: concurrent conflicting write for %s", model.ErrConflict, desc)
		}
		return os.Rename(tmpName, target)
	}
	return nil
}
