package main

import (
	"fmt"
	"io"
	"strings"

	"github.com/cdsap/agent-build-reuse/cli/internal/checkpoint"
	"github.com/cdsap/agent-build-reuse/cli/internal/cli"
	"github.com/cdsap/agent-build-reuse/cli/internal/hooks"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

func handleCheckpoint(args []string, workingDir, stateDir string, sessionStore *store.FileSessionStore, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		return 1
	}
	sub, rest := args[0], args[1:]
	repoID := cli.FlagValueOr(rest, "--repo", cli.RepoIDFromDir(workingDir))
	coord := checkpoint.NewCheckpointCoordinator(workingDir, stateDir)
	sessionID := resolveSessionID(cli.FlagValue(rest, "--session"), repoID, cli.RepoIDFromDir(workingDir), sessionStore)
	namespace := cli.FlagValueOr(rest, "--namespace", "default")
	requiredTasks := cli.FlagValues(rest, "--validate")
	staged := cli.HasFlag(rest, "--staged")

	switch sub {
	case "inspect", "create":
		state, res, err := coord.InspectCandidate(sessionID, requiredTasks, nil, staged)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		tree := ""
		if state.GitTreeSHA != nil {
			tree = *state.GitTreeSHA
		}
		fmt.Fprintf(stdout, "Target tree: %s\n", tree)
		fmt.Fprintf(stdout, "Eligible: %v (%s)\n", res.Eligible, res.Detail)
		if !res.Eligible {
			fmt.Fprintf(stdout, "Rejection: %s\n", res.RejectionReason)
			return 1
		}
		ids := make([]string, 0, len(res.SelectedInvocations))
		for _, r := range res.SelectedInvocations {
			ids = append(ids, r.Invocation.InvocationID)
		}
		stagedEntries, _ := coord.StagingStore.ListEntries()
		fmt.Fprintf(stdout, "Selected invocations: %v\n", ids)
		fmt.Fprintf(stdout, "Staged entries: %d\n", len(stagedEntries))
		return 0

	case "promote":
		targetURL := cli.FlagValue(rest, "--target-cache")
		if targetURL == "" {
			fmt.Fprintln(stderr, "--target-cache <url> is required for checkpoint promote")
			return 1
		}
		mode := checkpoint.ModeFinalValidation
		switch cli.FlagValue(rest, "--mode") {
		case "session-all":
			mode = checkpoint.ModeSessionAllExperimental
		case "key-attributed":
			mode = checkpoint.ModeKeyAttributedOptIn
		}
		token := cli.ResolveToken(rest, "--token", "AGENT_BUILD_REUSE_PRODUCER_TOKEN")
		rep, err := coord.Promote(checkpoint.PromoteOptions{
			SessionID:            sessionID,
			RepositoryID:         repoID,
			Namespace:            namespace,
			RequiredTasks:        requiredTasks,
			TargetScopedCacheURL: targetURL,
			UpstreamReadCacheURL: cli.FlagValue(rest, "--upstream-url"),
			AuthHeader:           cli.BearerHeader(token),
			ProducerIdentity:     cli.FlagValue(rest, "--producer-identity"),
			Mode:                 mode,
			GradleVersion:        cli.FlagValueOr(rest, "--gradle-version", "9.7.1"),
			DryRun:               cli.HasFlag(rest, "--dry-run"),
			UseStagedTree:        staged,
		})
		if err != nil {
			fmt.Fprintln(stderr, "Promotion error:", err)
			return 1
		}
		cpID := ""
		if rep.Checkpoint != nil {
			cpID = rep.Checkpoint.CheckpointID
		}
		fmt.Fprintf(stdout, "Promotion success=%v dryRun=%v mode=%s validationMs=%d uploadMs=%d selected=%d/%d bytes=%d/%d checkpoint=%s\n",
			rep.Success, rep.DryRun, rep.Mode, rep.ValidationMs, rep.UploadMs,
			rep.SelectedEntriesCount, rep.TotalStagedEntries, rep.SelectedBytes, rep.TotalStagedBytes, cpID)
		if rep.Success {
			return 0
		}
		return 1

	case "publish":
		cpID := cli.FlagValue(rest, "--checkpoint")
		if cpID == "" {
			fmt.Fprintln(stderr, "--checkpoint <id> is required")
			return 1
		}
		commitRef := cli.FlagValueOr(rest, "--commit", "HEAD")
		binding, err := coord.BindCommit(repoID, namespace, cpID, commitRef)
		if err != nil {
			fmt.Fprintln(stderr, "Publish error:", err)
			return 1
		}
		fmt.Fprintf(stdout, "Bound commit %s (tree=%s) -> checkpoint %s\n", binding.CommitSHA, binding.TreeSHA, binding.CheckpointID)
		return 0

	default:
		fmt.Fprintf(stderr, "Unknown checkpoint subcommand: %s\n", sub)
		return 1
	}
}

func handleAgentEvent(args []string, workingDir, stateDir string, sessionStore *store.FileSessionStore, stdout, stderr io.Writer) int {
	rt := "codex"
	switch strings.ToLower(cli.FlagValue(args, "--adapter")) {
	case "claude-code", "claude":
		rt = "claude_code"
	}
	evType := "STOP"
	switch strings.ToUpper(cli.FlagValue(args, "--event")) {
	case "SESSION_START":
		evType = "SESSION_START"
	case "POST_TOOL_USE":
		evType = "POST_TOOL_USE"
	case "SESSION_END":
		evType = "SESSION_END"
	}
	sessionID := resolveSessionID(cli.FlagValue(args, "--session"), cli.RepoIDFromDir(workingDir), "", sessionStore)
	rec, err := hooks.NewAgentLifecycleAdapter(workingDir, stateDir).HandleEvent(rt, evType, sessionID)
	if err != nil {
		fmt.Fprintln(stderr, "Failed recording agent event:", err)
		return 1
	}
	tree := ""
	if rec.TreeSHA != nil {
		tree = *rec.TreeSHA
	}
	fmt.Fprintf(stdout, "Recorded agent event runtime=%s event=%s isFinal=%v tree=%s\n", rec.Runtime, rec.EventType, rec.IsFinal, tree)
	return 0
}
