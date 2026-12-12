package checkpoint

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/gitid"
	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

type CheckpointCoordinator struct {
	RepoDir         string
	StateDir        string
	JournalStore    *store.FileInvocationJournalStore
	StagingStore    *store.StagingCacheStore
	CheckpointStore *store.LocalFileStore
	HTTPClient      *http.Client
}

func NewCheckpointCoordinator(repoDir, stateDir string) *CheckpointCoordinator {
	if stateDir == "" {
		stateDir = filepath.Join(repoDir, ".agent-build-reuse")
	}
	return &CheckpointCoordinator{
		RepoDir:         repoDir,
		StateDir:        stateDir,
		JournalStore:    store.NewFileInvocationJournalStore(filepath.Join(stateDir, "journal")),
		StagingStore:    store.NewStagingCacheStore(filepath.Join(stateDir, "staging-cache")),
		CheckpointStore: store.NewLocalFileStore(filepath.Join(stateDir, "store")),
		HTTPClient:      &http.Client{Timeout: 30 * time.Second},
	}
}

func (c *CheckpointCoordinator) InspectCandidate(sessionID string, requiredTasks []string, externalInputs map[string]string, useStagedTree bool) (model.SourceState, CandidateSelectionResult, error) {
	id := gitid.NewWorkingTreeIdentity(c.RepoDir)
	state, err := id.ComputeSourceState(externalInputs)
	if err != nil {
		return model.SourceState{}, CandidateSelectionResult{}, err
	}
	if useStagedTree {
		staged, err := id.ComputeStagedTreeSHA()
		if err != nil {
			return model.SourceState{}, CandidateSelectionResult{}, err
		}
		state.GitTreeSHA = model.StrPtr(staged)
	}
	invs, err := c.JournalStore.ListInvocations(sessionID)
	if err != nil {
		return model.SourceState{}, CandidateSelectionResult{}, err
	}
	return state, SelectCandidate(invs, state, requiredTasks), nil
}

type PromoteOptions struct {
	SessionID            string
	RepositoryID         string
	Namespace            string
	RequiredTasks        []string
	TargetScopedCacheURL string
	ProducerIdentity     string
	Mode                 string
	GradleVersion        string
	DryRun               bool
	UseStagedTree        bool
	UpstreamReadCacheURL string
	AuthHeader           string
	ValidationRunner     func(freshWorkspace, valSessionID, valInvocationID string) int
}

func (c *CheckpointCoordinator) Promote(opts PromoteOptions) (PromotionReport, error) {
	if opts.Namespace == "" {
		opts.Namespace = "default"
	}
	if opts.ProducerIdentity == "" {
		opts.ProducerIdentity = "trusted-agent"
	}
	if opts.Mode == "" {
		opts.Mode = ModeFinalValidation
	}

	targetState, selection, err := c.InspectCandidate(opts.SessionID, opts.RequiredTasks, nil, opts.UseStagedTree)
	if err != nil {
		return PromotionReport{}, err
	}
	if !selection.Eligible {
		return PromotionReport{}, fmt.Errorf("no eligible checkpoint candidate: %s — %s", selection.RejectionReason, selection.Detail)
	}
	treeSHA := *targetState.GitTreeSHA

	var plan PromotionPlan
	var validationMs int64

	if opts.Mode == ModeKeyAttributedOptIn {
		obs, _ := c.JournalStore.ReadKeyObservations(opts.SessionID)
		dec := SelectAttributedKeysOrFallback(opts.GradleVersion, opts.RequiredTasks, obs, false)
		if dec.CompleteCoverage {
			plan, err = c.planForAttributedKeys(dec.SelectedKeys)
			if err != nil {
				return PromotionReport{}, err
			}
		} else {
			opts.Mode = ModeFinalValidation
		}
	}

	if opts.Mode == ModeFinalValidation {
		valSessionID := opts.SessionID + "-val"
		valInvocationID := "val-" + model.NewUUIDv4()
		freshWs, err := os.MkdirTemp("", "abr-final-validation-*")
		if err != nil {
			return PromotionReport{}, err
		}
		defer os.RemoveAll(freshWs)

		if err := c.exportGitTree(treeSHA, freshWs); err != nil {
			return PromotionReport{}, err
		}
		_ = c.JournalStore.WriteActiveInvocation(model.ActiveInvocationPointer{
			SchemaVersion: model.SchemaVersionV1,
			SessionID:     valSessionID,
			InvocationID:  valInvocationID,
			CreatedAt:     time.Now().UTC().Format(time.RFC3339Nano),
		})
		t0 := time.Now()
		var exitCode int
		if opts.ValidationRunner != nil {
			exitCode = opts.ValidationRunner(freshWs, valSessionID, valInvocationID)
		} else {
			exitCode = c.runDefaultGradleValidation(freshWs, opts.RequiredTasks, valSessionID, opts.UpstreamReadCacheURL)
		}
		validationMs = time.Since(t0).Milliseconds()
		_ = c.JournalStore.ClearActiveInvocation(valSessionID)
		if exitCode != 0 {
			return PromotionReport{}, fmt.Errorf("final validation build failed with exit code %d", exitCode)
		}
		events, err := c.JournalStore.ReadCacheEvents(valSessionID, valInvocationID)
		if err != nil {
			return PromotionReport{}, err
		}
		plan, err = c.planFromEvents(ModeFinalValidation, events)
		if err != nil {
			return PromotionReport{}, err
		}
	} else if opts.Mode == ModeSessionAllExperimental {
		plan, err = c.planFromEvents(ModeSessionAllExperimental, nil)
		if err != nil {
			return PromotionReport{}, err
		}
	}

	return c.executePromotion(plan, opts, targetState, selection, validationMs)
}

func (c *CheckpointCoordinator) BindCommit(repositoryID, namespace, checkpointID, commitRef string) (model.CommitBinding, error) {
	if commitRef == "" {
		commitRef = "HEAD"
	}
	cp, err := c.CheckpointStore.ReadCheckpoint(repositoryID, namespace, checkpointID)
	if err != nil {
		return model.CommitBinding{}, err
	}
	if cp == nil {
		return model.CommitBinding{}, fmt.Errorf("checkpoint not found: %s", checkpointID)
	}
	digest, err := c.CheckpointStore.CheckpointDigest(repositoryID, namespace, checkpointID)
	if err != nil {
		return model.CommitBinding{}, err
	}
	id := gitid.NewWorkingTreeIdentity(c.RepoDir)
	commitSHA, err := id.RevParse(commitRef)
	if err != nil {
		return model.CommitBinding{}, err
	}
	commitTree, err := id.ComputeCommitTreeSHA(commitRef)
	if err != nil {
		return model.CommitBinding{}, err
	}
	if cp.SourceState.GitTreeSHA == nil || *cp.SourceState.GitTreeSHA != commitTree {
		return model.CommitBinding{}, fmt.Errorf("commit %s tree (%s) does not match checkpoint %s tree", commitSHA, commitTree, checkpointID)
	}
	binding := model.CommitBinding{
		SchemaVersion:    model.SchemaVersionV1,
		RepositoryID:     repositoryID,
		Namespace:        namespace,
		CommitSHA:        commitSHA,
		TreeSHA:          commitTree,
		CheckpointID:     checkpointID,
		CheckpointDigest: digest,
		Revision:         1,
		PublishedAt:      time.Now().UTC().Format(time.RFC3339Nano),
	}
	return c.CheckpointStore.BindCommit(binding, nil)
}

func (c *CheckpointCoordinator) exportGitTree(treeSHA, destDir string) error {
	archiveCmd := exec.Command("git", "archive", treeSHA)
	archiveCmd.Dir = c.RepoDir
	tarCmd := exec.Command("tar", "-x", "-C", destDir)
	pipe, err := archiveCmd.StdoutPipe()
	if err != nil {
		return err
	}
	tarCmd.Stdin = pipe
	if err := archiveCmd.Start(); err != nil {
		return err
	}
	if err := tarCmd.Run(); err != nil {
		_ = archiveCmd.Wait()
		return err
	}
	return archiveCmd.Wait()
}

func (c *CheckpointCoordinator) runDefaultGradleValidation(freshWs string, tasks []string, valSessionID, upstreamURL string) int {
	wrapper := "./gradlew"
	if runtime.GOOS == "windows" {
		wrapper = "gradlew.bat"
	}
	args := append([]string{}, tasks...)
	args = append(args,
		"--no-daemon",
		"--build-cache",
		"-PagentBuildReuse.sessionId="+valSessionID,
		"-PagentBuildReuse.journalDir="+c.JournalStore.JournalRoot,
		"-PagentBuildReuse.stagingCache.enabled=true",
		"-PagentBuildReuse.stagingCache.dir="+c.StagingStore.RootDir,
	)
	if upstreamURL != "" {
		args = append(args, "-PagentBuildReuse.stagingCache.upstreamUrl="+upstreamURL)
	}
	cmd := exec.Command(wrapper, args...)
	cmd.Dir = freshWs
	if err := cmd.Run(); err != nil {
		return 1
	}
	return 0
}
