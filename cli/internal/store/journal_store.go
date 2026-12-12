package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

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
