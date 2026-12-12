package store

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

// FileSessionStore stores agent sessions under `.agent-build-reuse/sessions/<sessionId>.json`.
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
