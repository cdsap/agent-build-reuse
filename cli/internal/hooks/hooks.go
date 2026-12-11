package hooks

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/checkpoint"
	"github.com/cdsap/agent-build-reuse/cli/internal/gitid"
	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

const (
	ManagedMarker    = "AGENT_BUILD_REUSE_MANAGED_HOOK_V1"
	UserBackupSuffix = ".abr-user-original"
	ZeroSHA          = "0000000000000000000000000000000000000000"
	PolicyBestEffort = "BEST_EFFORT"
	PolicyStrict     = "STRICT"
)

var ManagedHooks = []string{"pre-commit", "post-commit", "pre-push"}

type PendingCommitCandidate struct {
	SchemaVersion int    `json:"schemaVersion"`
	RepositoryID  string `json:"repositoryId"`
	Namespace     string `json:"namespace"`
	SessionID     string `json:"sessionId"`
	StagedTreeSHA string `json:"stagedTreeSha"`
	CheckpointID  string `json:"checkpointId"`
	CreatedAt     string `json:"createdAt"`
}

type PushRefUpdate struct {
	LocalRef  string
	LocalSHA  string
	RemoteRef string
	RemoteSHA string
}

func (u PushRefUpdate) IsDeletion() bool { return u.LocalSHA == ZeroSHA }

func ParsePushStdinLines(lines []string) []PushRefUpdate {
	var out []PushRefUpdate
	for _, line := range lines {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) >= 4 {
			out = append(out, PushRefUpdate{
				LocalRef:  fields[0],
				LocalSHA:  fields[1],
				RemoteRef: fields[2],
				RemoteSHA: fields[3],
			})
		}
	}
	return out
}

type HookExecutionResult struct {
	ExitCode     int
	Status       string
	BoundCommits []model.CommitBinding
	DeclinedRefs map[string]string
}

type GitHooksManager struct {
	RepoDir    string
	CLICommand string
}

func NewGitHooksManager(repoDir, cliCommand string) *GitHooksManager {
	if cliCommand == "" {
		cliCommand = "agent-build-reuse"
	}
	return &GitHooksManager{RepoDir: repoDir, CLICommand: cliCommand}
}

func (m *GitHooksManager) ResolveHooksDir() (string, error) {
	if configured, err := m.runGit("config", "--get", "core.hooksPath"); err == nil {
		trimmed := strings.TrimSpace(configured)
		if trimmed != "" {
			if filepath.IsAbs(trimmed) {
				return filepath.Clean(trimmed), nil
			}
			return filepath.Clean(filepath.Join(m.RepoDir, trimmed)), nil
		}
	}
	gitDirRaw, err := m.runGit("rev-parse", "--git-dir")
	if err != nil {
		return "", err
	}
	gitDir := strings.TrimSpace(gitDirRaw)
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Clean(filepath.Join(m.RepoDir, gitDir))
	}
	return filepath.Join(gitDir, "hooks"), nil
}

func (m *GitHooksManager) Install(hookNames []string) ([]string, error) {
	if len(hookNames) == 0 {
		hookNames = ManagedHooks
	}
	hooksDir, err := m.ResolveHooksDir()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(hooksDir, 0o755); err != nil {
		return nil, err
	}
	var installed []string
	for _, hook := range hookNames {
		hookFile := filepath.Join(hooksDir, hook)
		backupFile := filepath.Join(hooksDir, hook+UserBackupSuffix)
		if existingBytes, err := os.ReadFile(hookFile); err == nil {
			if !strings.Contains(string(existingBytes), ManagedMarker) {
				if _, berr := os.Stat(backupFile); os.IsNotExist(berr) {
					if err := os.Rename(hookFile, backupFile); err != nil {
						return nil, err
					}
				}
			}
		}
		absBackup, _ := filepath.Abs(backupFile)
		script := renderHookScript(m.CLICommand, hook, absBackup)
		if err := os.WriteFile(hookFile, []byte(script), 0o755); err != nil {
			return nil, err
		}
		installed = append(installed, hook)
	}
	return installed, nil
}

func (m *GitHooksManager) Uninstall(hookNames []string) ([]string, error) {
	if len(hookNames) == 0 {
		hookNames = ManagedHooks
	}
	hooksDir, err := m.ResolveHooksDir()
	if err != nil {
		return nil, err
	}
	var removed []string
	for _, hook := range hookNames {
		hookFile := filepath.Join(hooksDir, hook)
		backupFile := filepath.Join(hooksDir, hook+UserBackupSuffix)
		content, err := os.ReadFile(hookFile)
		if err != nil {
			continue
		}
		if strings.Contains(string(content), ManagedMarker) {
			_ = os.Remove(hookFile)
			if _, berr := os.Stat(backupFile); berr == nil {
				if err := os.Rename(backupFile, hookFile); err == nil {
					_ = os.Chmod(hookFile, 0o755)
				}
			}
			removed = append(removed, hook)
		}
	}
	return removed, nil
}

func renderHookScript(cliCmd, hook, absBackup string) string {
	return fmt.Sprintf(`#!/usr/bin/env sh
# %s
set -e
if [ "${AGENT_BUILD_REUSE_HOOK_ACTIVE:-0}" = "1" ]; then exit 0; fi
export AGENT_BUILD_REUSE_HOOK_ACTIVE=1
ORIG_HOOK="%s"
if [ -x "$ORIG_HOOK" ]; then
  "$ORIG_HOOK" "$@"
fi
if command -v %s >/dev/null 2>&1; then
  if [ "${AGENT_BUILD_REUSE_STRICT_HOOKS:-false}" = "true" ]; then
    %s hooks %s --strict "$@"
  else
    %s hooks %s "$@" || true
  fi
fi
`, ManagedMarker, absBackup, cliCmd, cliCmd, hook, cliCmd, hook)
}

func (m *GitHooksManager) runGit(args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = m.RepoDir
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	if err := cmd.Run(); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// GitHookHandlers

type GitHookHandlers struct {
	RepoDir     string
	StateDir    string
	Coordinator *checkpoint.CheckpointCoordinator
	PendingFile string
}

func NewGitHookHandlers(repoDir, stateDir string) *GitHookHandlers {
	if stateDir == "" {
		stateDir = filepath.Join(repoDir, ".agent-build-reuse")
	}
	return &GitHookHandlers{
		RepoDir:     repoDir,
		StateDir:    stateDir,
		Coordinator: checkpoint.NewCheckpointCoordinator(repoDir, stateDir),
		PendingFile: filepath.Join(stateDir, "pending-commit-candidate.json"),
	}
}

func (h *GitHookHandlers) HandlePreCommit(sessionID, repositoryID, namespace string, requiredTasks []string, policy string) HookExecutionResult {
	if namespace == "" {
		namespace = "default"
	}
	id := gitid.NewWorkingTreeIdentity(h.RepoDir)
	stagedTree, err := id.ComputeStagedTreeSHA()
	if err != nil {
		exit := 0
		if policy == PolicyStrict {
			exit = 1
		}
		return HookExecutionResult{ExitCode: exit, Status: "ERROR:" + err.Error()}
	}
	targetState, selection, err := h.Coordinator.InspectCandidate(sessionID, requiredTasks, nil, true)
	if err != nil || !selection.Eligible {
		_ = os.Remove(h.PendingFile)
		exit := 0
		if policy == PolicyStrict {
			exit = 1
		}
		reason := selection.RejectionReason
		detail := selection.Detail
		if err != nil {
			reason = "INSPECT_ERROR"
			detail = err.Error()
		}
		return HookExecutionResult{
			ExitCode:     exit,
			Status:       "DECLINED:" + reason,
			DeclinedRefs: map[string]string{"STAGED": reason + ": " + detail},
		}
	}

	cpID := "cp-" + stagedTree[:16]
	existing, _ := h.Coordinator.CheckpointStore.ReadCheckpoint(repositoryID, namespace, cpID)
	if existing == nil {
		var invIDs []string
		for _, rec := range selection.SelectedInvocations {
			invIDs = append(invIDs, rec.Invocation.InvocationID)
		}
		sortedReq := append([]string(nil), requiredTasks...)
		sort.Strings(sortedReq)
		cp := model.Checkpoint{
			SchemaVersion:         model.SchemaVersionV1,
			CheckpointID:          cpID,
			RepositoryID:          repositoryID,
			Namespace:             namespace,
			SourceState:           targetState,
			SelectedInvocationIDs: invIDs,
			RequestedTaskCoverage: sortedReq,
			CacheEntries:          []model.CacheEntry{},
			StateArtifacts:        []model.StateArtifact{},
			TrustPolicy:           model.TrustPolicy{ProducerType: "trusted-agent", ProducerIdentity: "git-pre-commit"},
			CreatedAt:             time.Now().UTC().Format(time.RFC3339Nano),
		}
		_, _ = h.Coordinator.CheckpointStore.PublishCheckpoint(cp)
	}

	pending := PendingCommitCandidate{
		SchemaVersion: model.SchemaVersionV1,
		RepositoryID:  repositoryID,
		Namespace:     namespace,
		SessionID:     sessionID,
		StagedTreeSHA: stagedTree,
		CheckpointID:  cpID,
		CreatedAt:     time.Now().UTC().Format(time.RFC3339Nano),
	}
	_ = os.MkdirAll(filepath.Dir(h.PendingFile), 0o755)
	if data, err := model.CanonicalMarshal(pending); err == nil {
		_ = os.WriteFile(h.PendingFile, data, 0o644)
	}
	return HookExecutionResult{ExitCode: 0, Status: "CANDIDATE_READY:" + cpID}
}

func (h *GitHookHandlers) HandlePostCommit(policy string) HookExecutionResult {
	data, err := os.ReadFile(h.PendingFile)
	if err != nil {
		return HookExecutionResult{ExitCode: 0, Status: "NO_PENDING_CANDIDATE"}
	}
	_ = os.Remove(h.PendingFile)
	pending, err := model.DecodeVersioned[PendingCommitCandidate](data, model.SchemaVersionV1)
	if err != nil {
		exit := 0
		if policy == PolicyStrict {
			exit = 1
		}
		return HookExecutionResult{ExitCode: exit, Status: "INVALID_PENDING_CANDIDATE"}
	}

	id := gitid.NewWorkingTreeIdentity(h.RepoDir)
	headCommit, err := id.RevParse("HEAD")
	if err != nil {
		exit := 0
		if policy == PolicyStrict {
			exit = 1
		}
		return HookExecutionResult{ExitCode: exit, Status: "GIT_HEAD_UNRESOLVABLE"}
	}
	headTree, err := id.ComputeCommitTreeSHA("HEAD")
	if err != nil || headTree != pending.StagedTreeSHA {
		exit := 0
		if policy == PolicyStrict {
			exit = 1
		}
		return HookExecutionResult{
			ExitCode:     exit,
			Status:       "TREE_MISMATCH_DECLINED",
			DeclinedRefs: map[string]string{headCommit: fmt.Sprintf("HEAD tree %s != candidate staged tree %s", headTree, pending.StagedTreeSHA)},
		}
	}

	binding, err := h.Coordinator.BindCommit(pending.RepositoryID, pending.Namespace, pending.CheckpointID, headCommit)
	if err != nil {
		exit := 0
		if policy == PolicyStrict {
			exit = 1
		}
		return HookExecutionResult{ExitCode: exit, Status: "BIND_FAILED:" + err.Error()}
	}
	return HookExecutionResult{
		ExitCode:     0,
		Status:       "BOUND:" + binding.CheckpointID,
		BoundCommits: []model.CommitBinding{binding},
	}
}

func (h *GitHookHandlers) HandlePrePush(repositoryID, namespace string, updates []PushRefUpdate, policy string) HookExecutionResult {
	if namespace == "" {
		namespace = "default"
	}
	id := gitid.NewWorkingTreeIdentity(h.RepoDir)
	var bound []model.CommitBinding
	declined := map[string]string{}

	for _, upd := range updates {
		if upd.IsDeletion() {
			continue
		}
		commitTree, err := id.ComputeCommitTreeSHA(upd.LocalSHA)
		if err != nil {
			declined[upd.LocalRef] = "UNRESOLVABLE_COMMIT:" + upd.LocalSHA
			continue
		}
		binding, _ := h.Coordinator.CheckpointStore.FindByCommit(repositoryID, namespace, upd.LocalSHA)
		if binding == nil {
			if treeBinding, _ := h.Coordinator.CheckpointStore.FindByTree(repositoryID, namespace, commitTree); treeBinding != nil {
				if b, err := h.Coordinator.BindCommit(repositoryID, namespace, treeBinding.CheckpointID, upd.LocalSHA); err == nil {
					binding = &b
				}
			} else {
				cpID := "cp-" + commitTree[:16]
				if cp, _ := h.Coordinator.CheckpointStore.ReadCheckpoint(repositoryID, namespace, cpID); cp != nil && cp.SourceState.GitTreeSHA != nil && *cp.SourceState.GitTreeSHA == commitTree {
					if b, err := h.Coordinator.BindCommit(repositoryID, namespace, cpID, upd.LocalSHA); err == nil {
						binding = &b
					}
				}
			}
		}
		if binding == nil {
			declined[upd.LocalRef] = "NO_MATCHING_CHECKPOINT"
			continue
		}
		bound = append(bound, *binding)
	}

	exit := 0
	if policy == PolicyStrict && len(declined) > 0 {
		exit = 1
	}
	status := "READY"
	if len(declined) > 0 {
		status = "PARTIAL_OR_FALLBACK"
	}
	return HookExecutionResult{
		ExitCode:     exit,
		Status:       status,
		BoundCommits: bound,
		DeclinedRefs: declined,
	}
}

// AgentLifecycleAdapter (Codex & Claude Code — Stop NEVER marks final).

type AgentCandidateEvent struct {
	SchemaVersion int     `json:"schemaVersion"`
	Runtime       string  `json:"runtime"`
	EventType     string  `json:"eventType"`
	SessionID     string  `json:"sessionId"`
	TreeSHA       *string `json:"treeSha,omitempty"`
	IsFinal       bool    `json:"isFinal"`
	RecordedAt    string  `json:"recordedAt"`
}

type AgentLifecycleAdapter struct {
	RepoDir   string
	EventsDir string
}

func NewAgentLifecycleAdapter(repoDir, stateDir string) *AgentLifecycleAdapter {
	if stateDir == "" {
		stateDir = filepath.Join(repoDir, ".agent-build-reuse")
	}
	return &AgentLifecycleAdapter{
		RepoDir:   repoDir,
		EventsDir: filepath.Join(stateDir, "agent-events"),
	}
}

func (a *AgentLifecycleAdapter) HandleEvent(runtimeName, eventType, sessionID string) (AgentCandidateEvent, error) {
	var treePtr *string
	if st, err := gitid.NewWorkingTreeIdentity(a.RepoDir).ComputeSourceState(nil); err == nil {
		treePtr = st.GitTreeSHA
	}
	rec := AgentCandidateEvent{
		SchemaVersion: model.SchemaVersionV1,
		Runtime:       strings.ToLower(runtimeName),
		EventType:     strings.ToUpper(eventType),
		SessionID:     sessionID,
		TreeSHA:       treePtr,
		IsFinal:       false, // Stop/turn events NEVER prove finality
		RecordedAt:    time.Now().UTC().Format(time.RFC3339Nano),
	}
	if err := os.MkdirAll(a.EventsDir, 0o755); err != nil {
		return rec, err
	}
	line, err := model.CanonicalMarshal(rec)
	if err != nil {
		return rec, err
	}
	f, err := os.OpenFile(filepath.Join(a.EventsDir, sessionID+".jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return rec, err
	}
	defer f.Close()
	_, err = f.Write(append(line, '\n'))
	return rec, err
}
