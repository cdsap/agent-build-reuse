package projectstate

import (
	"fmt"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/gitid"
	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

// PublishOptions configures publishing a captured set of project-state artifacts
// as a Checkpoint and optionally binding a Git commit to it.
type PublishOptions struct {
	WorkspaceDir          string
	RepositoryID          string
	Namespace             string
	Profile               string
	CheckpointID          string
	ProducerIdentity      string
	RequestedTaskCoverage []string
	Artifacts             []model.StateArtifact
	BindCommitRef         string
}

// PublishResult summarizes the published checkpoint and optional commit binding.
type PublishResult struct {
	CheckpointID     string
	CheckpointDigest string
	Binding          *model.CommitBinding
}

// PublishCapturedCheckpoint publishes captured project-state artifacts as an immutable
// checkpoint and, when BindCommitRef is set, verifies exact tree equality before binding.
func PublishCapturedCheckpoint(manifestStore store.ManifestStore, opts PublishOptions) (PublishResult, error) {
	if opts.Namespace == "" {
		opts.Namespace = "default"
	}
	if opts.ProducerIdentity == "" {
		opts.ProducerIdentity = "remote-dev-agent"
	}

	id := gitid.NewWorkingTreeIdentity(opts.WorkspaceDir)
	srcState, err := id.ComputeSourceState(nil)
	if err != nil || srcState.GitTreeSHA == nil {
		return PublishResult{}, fmt.Errorf("computing source state for checkpoint publish: %w", err)
	}

	cpID := opts.CheckpointID
	if cpID == "" {
		cpID = "cp-" + (*srcState.GitTreeSHA)[:16]
	}

	cp := model.Checkpoint{
		SchemaVersion:         model.SchemaVersionV1,
		CheckpointID:          cpID,
		RepositoryID:          opts.RepositoryID,
		Namespace:             opts.Namespace,
		SourceState:           srcState,
		SelectedInvocationIDs: []string{"cli-capture"},
		RequestedTaskCoverage: opts.RequestedTaskCoverage,
		CacheEntries:          []model.CacheEntry{},
		StateArtifacts:        opts.Artifacts,
		TrustPolicy: model.TrustPolicy{
			ProducerType:            "trusted-agent",
			ProducerIdentity:        opts.ProducerIdentity,
			AllowIncrementalHistory: opts.Profile == ProfileIncrementalExperimental,
		},
		CreatedAt: time.Now().UTC().Format(time.RFC3339Nano),
	}

	cpDigest, err := manifestStore.PublishCheckpoint(cp)
	if err != nil {
		return PublishResult{}, fmt.Errorf("publishing checkpoint %s: %w", cpID, err)
	}

	res := PublishResult{
		CheckpointID:     cpID,
		CheckpointDigest: cpDigest,
	}

	if opts.BindCommitRef != "" {
		commitSHA, err := id.RevParse(opts.BindCommitRef)
		if err != nil {
			return res, fmt.Errorf("resolving commit ref %q: %w", opts.BindCommitRef, err)
		}
		commitTree, err := id.ComputeCommitTreeSHA(opts.BindCommitRef)
		if err != nil {
			return res, fmt.Errorf("resolving commit tree for %q: %w", opts.BindCommitRef, err)
		}
		if commitTree != *srcState.GitTreeSHA {
			return res, fmt.Errorf("refusing to bind commit %s: commit tree %s != working tree %s (commit changes first)", commitSHA, commitTree, *srcState.GitTreeSHA)
		}
		binding, err := manifestStore.BindCommit(model.CommitBinding{
			SchemaVersion:    model.SchemaVersionV1,
			RepositoryID:     opts.RepositoryID,
			Namespace:        opts.Namespace,
			CommitSHA:        commitSHA,
			TreeSHA:          commitTree,
			CheckpointID:     cpID,
			CheckpointDigest: cpDigest,
			Revision:         1,
			PublishedAt:      time.Now().UTC().Format(time.RFC3339Nano),
		}, nil)
		if err != nil {
			return res, fmt.Errorf("binding commit %s: %w", commitSHA, err)
		}
		res.Binding = &binding
	}

	return res, nil
}
