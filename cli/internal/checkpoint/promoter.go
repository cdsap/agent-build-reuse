package checkpoint

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

const (
	ModeFinalValidation        = "FINAL_VALIDATION"
	ModeSessionAllExperimental = "SESSION_ALL_EXPERIMENTAL"
	ModeKeyAttributedOptIn     = "KEY_ATTRIBUTED_OPT_IN"
)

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
		if existing, rerr := c.CheckpointStore.ReadCheckpoint(opts.RepositoryID, opts.Namespace, cpID); rerr == nil && existing != nil {
			// Deterministic checkpoint ID already published: preserve its original CreatedAt
			// so re-promoting identical entries is idempotent while differing content still conflicts.
			cp.CreatedAt = existing.CreatedAt
		}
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
