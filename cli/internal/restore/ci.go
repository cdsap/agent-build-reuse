package restore

import (
	"errors"
	"fmt"
	"path/filepath"

	"github.com/cdsap/agent-build-reuse/cli/internal/gitid"
	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/projectstate"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

type CostPolicy struct {
	EffectiveThroughputBytesPerSec int64
	VerifyAndUnpackMsPerMB         int64
	MeasuredCriticalPathAvoidedMs  int64
	DependencyClosureCoherent      bool
	MinNetGainMs                   int64
}

func DefaultCostPolicy(measuredSavingsMs, minNetGainMs int64) *CostPolicy {
	if minNetGainMs <= 0 {
		minNetGainMs = 500
	}
	return &CostPolicy{
		EffectiveThroughputBytesPerSec: 20 * 1024 * 1024,
		VerifyAndUnpackMsPerMB:         80,
		MeasuredCriticalPathAvoidedMs:  measuredSavingsMs,
		DependencyClosureCoherent:      true,
		MinNetGainMs:                   minNetGainMs,
	}
}

const (
	MatchModeExactCommit      = "EXACT_COMMIT"
	MatchModeExactTree        = "EXACT_TREE"
	MatchModeAncestorFallback = "ANCESTOR_FALLBACK"
)

type CiRestoreOptions struct {
	RepositoryID                        string
	Namespace                           string
	CommitRef                           string
	Profile                             string
	Compatibility                       model.CompatibilityRequirements
	ExternalInputs                      map[string]string
	AllowExperimentalHistory            bool
	FallbackToOutputsOnlyOnPathMismatch bool
	FallbackAncestors                   int
	FallbackCommitRefs                  []string
	IncludePathPrefixes                 []string
	CostPolicy                          *CostPolicy
}

type CiRestoreResult struct {
	Restored                bool
	FallbackToNormalBuild   bool
	DowngradedToOutputsOnly bool
	CheckpointID            string
	MatchMode               string
	MatchedCommitSHA        string
	RestoredArtifacts       int
	DeclinedArtifacts       map[string]string
	SkippedBeforeDownload   map[string]string
	CostEstimate            *projectstate.CostBenefitEstimate
	Reason                  string
}

type CiRestoreCoordinator struct {
	WorkspaceDir  string
	BlobStore     store.BlobStore
	ManifestStore store.ManifestStore
	Lookup        store.CheckpointLookup
}

func NewCiRestoreCoordinator(ws string, bs store.BlobStore, ms store.ManifestStore, lk store.CheckpointLookup) *CiRestoreCoordinator {
	return &CiRestoreCoordinator{WorkspaceDir: ws, BlobStore: bs, ManifestStore: ms, Lookup: lk}
}

func ForRemote(ws, remoteURL, repoID, namespace, bearerToken, signingSecret string) (*CiRestoreCoordinator, error) {
	remote, err := store.OpenRemoteStore(remoteURL, repoID, namespace, bearerToken, signingSecret)
	if err != nil {
		return nil, err
	}
	return NewCiRestoreCoordinator(ws, remote, remote, remote), nil
}

func (c *CiRestoreCoordinator) RestoreForCheckedOutCommit(opts CiRestoreOptions) CiRestoreResult {
	if opts.Namespace == "" {
		opts.Namespace = "default"
	}
	if opts.CommitRef == "" {
		opts.CommitRef = "HEAD"
	}
	if opts.Profile == "" {
		opts.Profile = projectstate.ProfileOutputsOnly
	}

	id := gitid.NewWorkingTreeIdentity(c.WorkspaceDir)
	checkedOutCommit, err := id.RevParse(opts.CommitRef)
	if err != nil {
		return CiRestoreResult{FallbackToNormalBuild: true, Reason: "GIT_COMMIT_UNRESOLVABLE: " + err.Error()}
	}
	checkedOutState, err := id.ComputeSourceState(opts.ExternalInputs)
	if err != nil {
		return CiRestoreResult{FallbackToNormalBuild: true, Reason: "SOURCE_IDENTITY_UNAVAILABLE: " + err.Error()}
	}
	if checkedOutState.GitTreeSHA == nil || *checkedOutState.GitTreeSHA == "" {
		return CiRestoreResult{FallbackToNormalBuild: true, Reason: "MISSING_TREE_SHA"}
	}
	checkedOutTree := *checkedOutState.GitTreeSHA

	matchMode := MatchModeExactCommit
	matchedCommit := checkedOutCommit
	expectedTree := checkedOutTree

	binding, err := c.Lookup.FindByCommit(opts.RepositoryID, opts.Namespace, checkedOutCommit)
	if err == nil && binding == nil {
		binding, err = c.Lookup.FindByTree(opts.RepositoryID, opts.Namespace, checkedOutTree)
		if err == nil && binding != nil {
			matchMode = MatchModeExactTree
		}
	}
	if err != nil {
		if errors.Is(err, model.ErrUnauthorized) {
			return CiRestoreResult{FallbackToNormalBuild: true, Reason: "UNAUTHORIZED_STORE_ACCESS: " + err.Error()}
		}
		return CiRestoreResult{FallbackToNormalBuild: true, Reason: "REMOTE_STORE_UNAVAILABLE: " + err.Error()}
	}

	// ABR-30: Optional bounded nearest-ancestor fallback (e.g. GitHub PR merge commits -> HEAD^2).
	if binding == nil && (opts.FallbackAncestors > 0 || len(opts.FallbackCommitRefs) > 0) {
		candidates := id.ResolveFallbackCommits(checkedOutCommit, opts.FallbackAncestors, opts.FallbackCommitRefs)
		for _, candCommit := range candidates {
			candTree, treeErr := id.ComputeCommitTreeSHA(candCommit)
			if treeErr != nil || candTree == "" {
				continue
			}
			candBinding, lerr := c.Lookup.FindByCommit(opts.RepositoryID, opts.Namespace, candCommit)
			if lerr == nil && candBinding == nil {
				candBinding, lerr = c.Lookup.FindByTree(opts.RepositoryID, opts.Namespace, candTree)
			}
			if lerr != nil {
				if errors.Is(lerr, model.ErrUnauthorized) {
					return CiRestoreResult{FallbackToNormalBuild: true, Reason: "UNAUTHORIZED_STORE_ACCESS: " + lerr.Error()}
				}
				return CiRestoreResult{FallbackToNormalBuild: true, Reason: "REMOTE_STORE_UNAVAILABLE: " + lerr.Error()}
			}
			if candBinding != nil && candBinding.TreeSHA == candTree {
				binding = candBinding
				matchMode = MatchModeAncestorFallback
				matchedCommit = candCommit
				expectedTree = candTree
				break
			}
		}
	}

	if binding == nil {
		return CiRestoreResult{FallbackToNormalBuild: true, Reason: "NO_CHECKPOINT_BINDING"}
	}

	// Synthetic PR merge protection
	if binding.TreeSHA != expectedTree {
		return CiRestoreResult{
			FallbackToNormalBuild: true,
			CheckpointID:          binding.CheckpointID,
			Reason:                fmt.Sprintf("SYNTHETIC_MERGE_TREE_MISMATCH: checkedOut=%s bound=%s", expectedTree, binding.TreeSHA),
		}
	}

	cp, err := c.ManifestStore.ReadCheckpoint(opts.RepositoryID, opts.Namespace, binding.CheckpointID)
	if err != nil {
		switch {
		case errors.Is(err, model.ErrUntrusted):
			return CiRestoreResult{FallbackToNormalBuild: true, CheckpointID: binding.CheckpointID, Reason: "UNTRUSTED_MANIFEST: " + err.Error()}
		case errors.Is(err, model.ErrCorruptedBlob):
			return CiRestoreResult{FallbackToNormalBuild: true, CheckpointID: binding.CheckpointID, Reason: "CORRUPTED_MANIFEST: " + err.Error()}
		default:
			return CiRestoreResult{FallbackToNormalBuild: true, CheckpointID: binding.CheckpointID, Reason: "CHECKPOINT_READ_FAILED: " + err.Error()}
		}
	}
	if cp == nil {
		return CiRestoreResult{FallbackToNormalBuild: true, CheckpointID: binding.CheckpointID, Reason: "CHECKPOINT_MANIFEST_MISSING"}
	}

	if cp.SourceState.GitTreeSHA == nil || *cp.SourceState.GitTreeSHA != expectedTree ||
		cp.SourceState.ExternalInputsDigest != checkedOutState.ExternalInputsDigest {
		return CiRestoreResult{
			FallbackToNormalBuild: true,
			CheckpointID:          cp.CheckpointID,
			Reason:                "SOURCE_OR_EXTERNAL_INPUT_MISMATCH",
		}
	}

	var eligible []model.StateArtifact
	for _, art := range cp.StateArtifacts {
		if opts.Profile == projectstate.ProfileOutputsOnly && art.Profile != projectstate.ProfileOutputsOnly {
			continue
		}
		eligible = append(eligible, art)
	}

	effectiveAllowExp := opts.AllowExperimentalHistory && opts.Profile == projectstate.ProfileIncrementalExperimental
	wsAbs, _ := filepath.Abs(c.WorkspaceDir)
	curWsDigest := model.SHA256String(filepath.Clean(wsAbs))

	// ABR-15 + ABR-39: Pre-download path-prefix filter and compatibility check (zero HTTP blob GETs on mismatch/filter).
	skippedBefore := map[string]string{}
	filteredEligible, filteredOut := projectstate.FilterArtifactsByPrefixes(eligible, opts.IncludePathPrefixes, effectiveAllowExp)
	for k, v := range filteredOut {
		skippedBefore[k] = v
	}

	var compatible []model.StateArtifact
	historyPathMismatch := false

	for _, art := range filteredEligible {
		if failReason := projectstate.CheckArtifactCompatibility(art, opts.Compatibility, curWsDigest, effectiveAllowExp); failReason != "" {
			skippedBefore[art.LogicalPath] = failReason
			if failReason == "INCOMPATIBLE_WORKSPACE_PATH" &&
				(art.Kind == "INCREMENTAL_HISTORY_ARCHIVE" || art.Kind == projectstate.KindIncrementalHistoryCAS) {
				historyPathMismatch = true
			}
		} else {
			compatible = append(compatible, art)
		}
	}

	if historyPathMismatch && !opts.FallbackToOutputsOnlyOnPathMismatch {
		for _, art := range compatible {
			skippedBefore[art.LogicalPath] = "SKIPPED_DUE_TO_HISTORY_WORKSPACE_PATH_MISMATCH"
		}
		return CiRestoreResult{
			Restored:              false,
			FallbackToNormalBuild: true,
			CheckpointID:          cp.CheckpointID,
			DeclinedArtifacts:     skippedBefore,
			SkippedBeforeDownload: skippedBefore,
			Reason:                "WORKSPACE_PATH_MISMATCH_SKIPPED_BEFORE_DOWNLOAD",
		}
	}

	if len(compatible) == 0 && len(eligible) > 0 {
		return CiRestoreResult{
			Restored:              false,
			FallbackToNormalBuild: true,
			CheckpointID:          cp.CheckpointID,
			DeclinedArtifacts:     skippedBefore,
			SkippedBeforeDownload: skippedBefore,
			Reason:                "ALL_ARTIFACTS_INCOMPATIBLE_BEFORE_DOWNLOAD",
		}
	}

	// ABR-16: Pre-download SelectiveRestoreEstimator cost/benefit gate.
	var estimate *projectstate.CostBenefitEstimate
	if opts.CostPolicy != nil && len(compatible) > 0 {
		var totalTransferBytes int64
		for _, art := range compatible {
			totalTransferBytes += art.SizeBytes
		}
		mbUnits := (totalTransferBytes + (1024*1024 - 1)) / (1024 * 1024)
		if mbUnits < 1 {
			mbUnits = 1
		}
		est := projectstate.EvaluateSelectiveRestore(
			totalTransferBytes,
			opts.CostPolicy.EffectiveThroughputBytesPerSec,
			mbUnits*opts.CostPolicy.VerifyAndUnpackMsPerMB,
			opts.CostPolicy.MeasuredCriticalPathAvoidedMs,
			opts.CostPolicy.DependencyClosureCoherent,
			opts.CostPolicy.MinNetGainMs,
		)
		estimate = &est
		if est.Recommendation == projectstate.RecommendSkipRestore {
			for _, art := range compatible {
				skippedBefore[art.LogicalPath] = "COST_BENEFIT_SKIPPED: " + est.Reason
			}
			return CiRestoreResult{
				Restored:              false,
				FallbackToNormalBuild: true,
				CheckpointID:          cp.CheckpointID,
				DeclinedArtifacts:     skippedBefore,
				SkippedBeforeDownload: skippedBefore,
				CostEstimate:          estimate,
				Reason:                "COST_BENEFIT_SKIPPED: " + est.Reason,
			}
		}
	}

	rep := projectstate.RestoreMixed(c.BlobStore, projectstate.RestoreRequest{
		WorkspaceDir:             c.WorkspaceDir,
		Artifacts:                compatible,
		CurrentCompatibility:     opts.Compatibility,
		AllowExperimentalHistory: effectiveAllowExp,
	})

	allDeclined := map[string]string{}
	for k, v := range skippedBefore {
		allDeclined[k] = v
	}
	for k, v := range rep.DeclinedReasons {
		allDeclined[k] = v
	}
	restoredAny := len(rep.RestoredArtifacts) > 0 || len(eligible) == 0
	downgraded := historyPathMismatch && opts.FallbackToOutputsOnlyOnPathMismatch && restoredAny
	reason := "ALL_ARTIFACTS_DECLINED"
	if downgraded {
		reason = "RESTORED_DOWNGRADED_OUTPUTS_ONLY_PATH_MISMATCH"
	} else if restoredAny {
		reason = "RESTORED_OK"
	}
	return CiRestoreResult{
		Restored:                restoredAny,
		FallbackToNormalBuild:   !restoredAny,
		DowngradedToOutputsOnly: downgraded,
		CheckpointID:            cp.CheckpointID,
		MatchMode:               matchMode,
		MatchedCommitSHA:        matchedCommit,
		RestoredArtifacts:       len(rep.RestoredArtifacts),
		DeclinedArtifacts:       allDeclined,
		SkippedBeforeDownload:   skippedBefore,
		CostEstimate:            estimate,
		Reason:                  reason,
	}
}
