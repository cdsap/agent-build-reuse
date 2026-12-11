package checkpoint

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/gitid"
	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

const (
	ModeFinalValidation        = "FINAL_VALIDATION"
	ModeSessionAllExperimental = "SESSION_ALL_EXPERIMENTAL"
	ModeKeyAttributedOptIn     = "KEY_ATTRIBUTED_OPT_IN"
)

type CandidateSelectionResult struct {
	Eligible            bool
	SelectedInvocations []model.InvocationRecord
	RejectionReason     string
	Detail              string
}

// SelectCandidate mirrors Kotlin CheckpointSelector (exact tree match, multi-invocation coverage,
// conservative failure invalidation).
func SelectCandidate(invocations []model.InvocationRecord, target model.SourceState, requiredTasks []string) CandidateSelectionResult {
	if target.GitTreeSHA == nil || *target.GitTreeSHA == "" {
		return CandidateSelectionResult{Eligible: false, RejectionReason: "MISSING_TARGET_TREE", Detail: "Target source state has no gitTreeSha"}
	}
	targetTree := *target.GitTreeSHA

	sorted := append([]model.InvocationRecord(nil), invocations...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Invocation.Sequence < sorted[j].Invocation.Sequence })

	var matching []model.InvocationRecord
	for _, rec := range sorted {
		if matchesSourceState(rec.Invocation.SourceBefore, target) &&
			rec.Invocation.SourceAfter != nil &&
			matchesSourceState(*rec.Invocation.SourceAfter, target) {
			matching = append(matching, rec)
		}
	}
	if len(matching) == 0 {
		return CandidateSelectionResult{
			Eligible:        false,
			RejectionReason: "NO_MATCHING_INVOCATION",
			Detail:          "No invocation matched target tree " + targetTree,
		}
	}

	// Conservative failure invalidation: track latest valid invocations since last failure on target tree
	var selected []model.InvocationRecord
	covered := map[string]bool{}
	for _, rec := range matching {
		if !rec.Completed || !rec.EligibleForCheckpoint || rec.Invocation.Outcome != "SUCCEEDED" {
			selected = nil
			covered = map[string]bool{}
			continue
		}
		selected = append(selected, rec)
		for _, t := range rec.Invocation.RequestedTasks {
			covered[t] = true
		}
		for _, t := range rec.Tasks {
			if t.Outcome != "FAILED" {
				covered[t.TaskPath] = true
			}
		}
	}

	if len(selected) == 0 {
		return CandidateSelectionResult{
			Eligible:        false,
			RejectionReason: "INVALIDATED_BY_FAILURE",
			Detail:          "Most recent invocation on target tree failed or was incomplete",
		}
	}

	var missing []string
	for _, req := range requiredTasks {
		if !isTaskCovered(req, covered) {
			missing = append(missing, req)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return CandidateSelectionResult{
			Eligible:        false,
			RejectionReason: "MISSING_REQUIRED_TASKS",
			Detail:          "Missing task coverage: " + strings.Join(missing, ", "),
		}
	}

	return CandidateSelectionResult{
		Eligible:            true,
		SelectedInvocations: selected,
		Detail:              fmt.Sprintf("Selected %d invocation(s) matching tree %s", len(selected), targetTree),
	}
}

func matchesSourceState(actual, target model.SourceState) bool {
	if actual.GitTreeSHA == nil || target.GitTreeSHA == nil {
		return false
	}
	return *actual.GitTreeSHA == *target.GitTreeSHA && actual.ExternalInputsDigest == target.ExternalInputsDigest
}

func isTaskCovered(required string, covered map[string]bool) bool {
	if covered[required] {
		return true
	}
	norm := required
	if !strings.HasPrefix(norm, ":") {
		norm = ":" + norm
	}
	if covered[norm] {
		return true
	}
	suffix := ":" + strings.TrimPrefix(required, ":")
	for k := range covered {
		if strings.HasSuffix(k, suffix) {
			return true
		}
	}
	return false
}

// VersionGatedKeyAttributionSelector (ABR-11 / ABR-17).

type KeyAttributionDecision struct {
	CompleteCoverage bool
	SelectedKeys     []string
	Unattributed     []string
	Reason           string
}

func SelectAttributedKeysOrFallback(gradleVersion string, requiredTasks []string, observations []model.TaskKeyObservation, incompleteTelemetry bool) KeyAttributionDecision {
	if gradleVersion != "9.7.1" {
		return KeyAttributionDecision{Unattributed: requiredTasks, Reason: "UNSUPPORTED_GRADLE_VERSION:" + gradleVersion}
	}
	if incompleteTelemetry {
		return KeyAttributionDecision{Unattributed: requiredTasks, Reason: "INCOMPLETE_TELEMETRY_INCLUDED_BUILD_OR_TRANSFORM"}
	}
	sorted := append([]model.TaskKeyObservation(nil), observations...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].InvocationSequence < sorted[j].InvocationSequence })
	latest := map[string]model.TaskKeyObservation{}
	for _, o := range sorted {
		latest[o.TaskPath] = o
	}
	var missing []string
	for _, req := range requiredTasks {
		if _, ok := latest[req]; !ok {
			missing = append(missing, req)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return KeyAttributionDecision{Unattributed: missing, Reason: "UNATTRIBUTED_REQUIRED_TASKS:" + strings.Join(missing, ",")}
	}
	keySet := map[string]bool{}
	for _, req := range requiredTasks {
		obs := latest[req]
		if obs.Origin == "LOCAL_AGENT" || obs.Origin == "STAGING_LOCAL" {
			keySet[obs.NativeKey] = true
		}
	}
	keys := make([]string, 0, len(keySet))
	for k := range keySet {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return KeyAttributionDecision{
		CompleteCoverage: true,
		SelectedKeys:     keys,
		Reason:           fmt.Sprintf("ATTRIBUTED_%d_TASKS_%d_LOCAL_KEYS", len(requiredTasks), len(keys)),
	}
}

// Promotion & CheckpointCoordinator

type PromotionPlan struct {
	Mode                 string
	TotalStagedEntries   int
	TotalStagedBytes     int64
	SelectedEntries      []model.StagedEntryMetadata
	ExcludedObsoleteKeys []string
	ExcludedUpstreamKeys []string
}

func (p PromotionPlan) SelectedBytes() int64 {
	var total int64
	for _, e := range p.SelectedEntries {
		total += e.SizeBytes
	}
	return total
}

type PromotionReport struct {
	Success               bool
	DryRun                bool
	Mode                  string
	ValidationMs          int64
	UploadMs              int64
	TotalStagedEntries    int
	TotalStagedBytes      int64
	SelectedEntriesCount  int
	SelectedBytes         int64
	UploadedCount         int
	SkippedAlreadyPresent int
	FailedKeys            map[string]string
	Checkpoint            *model.Checkpoint
	CheckpointDigest      string
}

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

func (c *CheckpointCoordinator) planForAttributedKeys(keys []string) (PromotionPlan, error) {
	allStaged, err := c.StagingStore.ListEntries()
	if err != nil {
		return PromotionPlan{}, err
	}
	byKey := map[string]model.StagedEntryMetadata{}
	var totalBytes int64
	for _, e := range allStaged {
		byKey[e.NativeKey] = e
		totalBytes += e.SizeBytes
	}
	var selected []model.StagedEntryMetadata
	var exclUp []string
	selSet := map[string]bool{}
	for _, k := range keys {
		m, ok := byKey[k]
		if !ok {
			continue
		}
		if m.Origin == "UPSTREAM_REMOTE" {
			exclUp = append(exclUp, k)
		} else {
			selected = append(selected, m)
			selSet[k] = true
		}
	}
	var exclObs []string
	for _, e := range allStaged {
		if !selSet[e.NativeKey] && e.Origin != "UPSTREAM_REMOTE" {
			exclObs = append(exclObs, e.NativeKey)
		}
	}
	return PromotionPlan{
		Mode:                 ModeKeyAttributedOptIn,
		TotalStagedEntries:   len(allStaged),
		TotalStagedBytes:     totalBytes,
		SelectedEntries:      selected,
		ExcludedObsoleteKeys: exclObs,
		ExcludedUpstreamKeys: exclUp,
	}, nil
}

func (c *CheckpointCoordinator) planFromEvents(mode string, events []model.CacheServiceEvent) (PromotionPlan, error) {
	allStaged, err := c.StagingStore.ListEntries()
	if err != nil {
		return PromotionPlan{}, err
	}
	byKey := map[string]model.StagedEntryMetadata{}
	var totalBytes int64
	for _, e := range allStaged {
		byKey[e.NativeKey] = e
		totalBytes += e.SizeBytes
	}
	if mode == ModeSessionAllExperimental {
		var local []model.StagedEntryMetadata
		var up []string
		for _, e := range allStaged {
			if e.Origin == "UPSTREAM_REMOTE" {
				up = append(up, e.NativeKey)
			} else {
				local = append(local, e)
			}
		}
		return PromotionPlan{
			Mode:                 mode,
			TotalStagedEntries:   len(allStaged),
			TotalStagedBytes:     totalBytes,
			SelectedEntries:      local,
			ExcludedUpstreamKeys: up,
		}, nil
	}

	observedLocal := map[string]bool{}
	exclUp := map[string]bool{}
	for _, ev := range events {
		if ev.Origin == "UPSTREAM_REMOTE" {
			exclUp[ev.NativeKey] = true
			continue
		}
		if ev.Hit || ev.Operation == "STORE" {
			if meta, ok := byKey[ev.NativeKey]; ok && meta.Origin != "UPSTREAM_REMOTE" {
				observedLocal[ev.NativeKey] = true
			}
		}
	}
	var selected []model.StagedEntryMetadata
	var exclObs []string
	for _, e := range allStaged {
		if observedLocal[e.NativeKey] {
			selected = append(selected, e)
		} else if e.Origin != "UPSTREAM_REMOTE" {
			exclObs = append(exclObs, e.NativeKey)
		} else {
			exclUp[e.NativeKey] = true
		}
	}
	upList := make([]string, 0, len(exclUp))
	for k := range exclUp {
		upList = append(upList, k)
	}
	sort.Strings(upList)
	return PromotionPlan{
		Mode:                 mode,
		TotalStagedEntries:   len(allStaged),
		TotalStagedBytes:     totalBytes,
		SelectedEntries:      selected,
		ExcludedObsoleteKeys: exclObs,
		ExcludedUpstreamKeys: upList,
	}, nil
}

func (c *CheckpointCoordinator) executePromotion(
	plan PromotionPlan,
	opts PromoteOptions,
	sourceState model.SourceState,
	selection CandidateSelectionResult,
	validationMs int64,
) (PromotionReport, error) {
	t0 := time.Now()
	failed := map[string]string{}
	uploaded := 0
	skipped := 0
	var promotedEntries []model.CacheEntry

	baseURL := strings.TrimRight(opts.TargetScopedCacheURL, "/")
	for _, entry := range plan.SelectedEntries {
		meta, payload, err := c.StagingStore.ReadVerified(entry.NativeKey)
		if err != nil || meta == nil {
			failed[entry.NativeKey] = fmt.Sprintf("read staging entry failed: %v", err)
			continue
		}
		if !opts.DryRun {
			targetURL := baseURL + "/" + entry.NativeKey
			// Conflict-checked idempotent PUT: check if already present with identical digest
			existingBytes, status, getErr := c.httpGet(targetURL, opts.AuthHeader)
			if getErr == nil && status == 200 {
				if model.SHA256Bytes(existingBytes) == meta.PayloadDigest {
					skipped++
				} else {
					failed[entry.NativeKey] = "CONFLICT_DIFFERENT_PAYLOAD"
					continue
				}
			} else {
				if putErr := c.httpPut(targetURL, payload, opts.AuthHeader); putErr != nil {
					failed[entry.NativeKey] = putErr.Error()
					continue
				}
				uploaded++
			}
		}
		promotedEntries = append(promotedEntries, model.CacheEntry{
			SchemaVersion: model.SchemaVersionV1,
			NativeKey:     meta.NativeKey,
			PayloadDigest: meta.PayloadDigest,
			SizeBytes:     meta.SizeBytes,
			Origin:        meta.Origin,
			InvocationID:  meta.InvocationID,
		})
	}
	uploadMs := time.Since(t0).Milliseconds()

	if len(failed) > 0 {
		return PromotionReport{
			Success:               false,
			DryRun:                opts.DryRun,
			Mode:                  plan.Mode,
			ValidationMs:          validationMs,
			UploadMs:              uploadMs,
			TotalStagedEntries:    plan.TotalStagedEntries,
			TotalStagedBytes:      plan.TotalStagedBytes,
			SelectedEntriesCount:  len(plan.SelectedEntries),
			SelectedBytes:         plan.SelectedBytes(),
			UploadedCount:         uploaded,
			SkippedAlreadyPresent: skipped,
			FailedKeys:            failed,
		}, nil
	}

	var invIDs []string
	for _, rec := range selection.SelectedInvocations {
		invIDs = append(invIDs, rec.Invocation.InvocationID)
	}
	cpID := deterministicCheckpointID(opts.RepositoryID, opts.Namespace, sourceState, opts.RequiredTasks, promotedEntries)
	reqTasksSorted := append([]string(nil), opts.RequiredTasks...)
	sort.Strings(reqTasksSorted)

	cp := model.Checkpoint{
		SchemaVersion:         model.SchemaVersionV1,
		CheckpointID:          cpID,
		RepositoryID:          opts.RepositoryID,
		Namespace:             opts.Namespace,
		SourceState:           sourceState,
		SelectedInvocationIDs: invIDs,
		RequestedTaskCoverage: reqTasksSorted,
		CacheEntries:          promotedEntries,
		StateArtifacts:        []model.StateArtifact{},
		TrustPolicy: model.TrustPolicy{
			ProducerType:     "trusted-agent",
			ProducerIdentity: opts.ProducerIdentity,
		},
		CreatedAt: time.Now().UTC().Format(time.RFC3339Nano),
	}

	var cpDigest string
	if !opts.DryRun {
		var pubErr error
		cpDigest, pubErr = c.CheckpointStore.PublishCheckpoint(cp)
		if pubErr != nil {
			return PromotionReport{}, pubErr
		}
	}

	return PromotionReport{
		Success:               true,
		DryRun:                opts.DryRun,
		Mode:                  plan.Mode,
		ValidationMs:          validationMs,
		UploadMs:              uploadMs,
		TotalStagedEntries:    plan.TotalStagedEntries,
		TotalStagedBytes:      plan.TotalStagedBytes,
		SelectedEntriesCount:  len(plan.SelectedEntries),
		SelectedBytes:         plan.SelectedBytes(),
		UploadedCount:         uploaded,
		SkippedAlreadyPresent: skipped,
		FailedKeys:            failed,
		Checkpoint:            &cp,
		CheckpointDigest:      cpDigest,
	}, nil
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

func deterministicCheckpointID(repoID, namespace string, state model.SourceState, reqTasks []string, entries []model.CacheEntry) string {
	tree := ""
	if state.GitTreeSHA != nil {
		tree = *state.GitTreeSHA
	}
	tasks := append([]string(nil), reqTasks...)
	sort.Strings(tasks)
	entryStrs := make([]string, 0, len(entries))
	for _, e := range entries {
		entryStrs = append(entryStrs, e.NativeKey+":"+e.PayloadDigest)
	}
	sort.Strings(entryStrs)
	digest := model.SHA256Parts([]string{
		repoID,
		namespace,
		tree,
		state.ExternalInputsDigest,
		strings.Join(tasks, ","),
		strings.Join(entryStrs, ","),
	})
	return "cp-" + strings.TrimPrefix(digest, model.SHA256Prefix)[:16]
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

func (c *CheckpointCoordinator) httpGet(url, authHeader string) ([]byte, int, error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, 0, err
	}
	if authHeader != "" {
		req.Header.Set("Authorization", authHeader)
	}
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return body, resp.StatusCode, err
}

func (c *CheckpointCoordinator) httpPut(url string, payload []byte, authHeader string) error {
	req, err := http.NewRequest(http.MethodPut, url, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	if authHeader != "" {
		req.Header.Set("Authorization", authHeader)
	}
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(b))
	}
	return nil
}
