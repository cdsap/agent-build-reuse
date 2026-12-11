package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/checkpoint"
	"github.com/cdsap/agent-build-reuse/cli/internal/gitid"
	"github.com/cdsap/agent-build-reuse/cli/internal/hooks"
	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/projectstate"
	"github.com/cdsap/agent-build-reuse/cli/internal/restore"
	"github.com/cdsap/agent-build-reuse/cli/internal/runner"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

func main() {
	wd, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(executeCLI(os.Args[1:], wd, os.Stdin, os.Stdout, os.Stderr))
}

func executeCLI(args []string, workingDir string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printUsage(stdout)
		return 0
	}
	stateDir := filepath.Join(workingDir, ".agent-build-reuse")
	sessionStore := store.NewFileSessionStore(filepath.Join(stateDir, "sessions"))
	journalStore := store.NewFileInvocationJournalStore(filepath.Join(stateDir, "journal"))

	switch args[0] {
	case "version", "--version", "-v":
		fmt.Fprintf(stdout, "agent-build-reuse %s (schema v%d)\n", model.CLIVersion, model.SchemaVersionV1)
		return 0
	case "session":
		return handleSession(args[1:], workingDir, sessionStore, journalStore, stdout, stderr)
	case "run":
		return handleRun(args[1:], workingDir, sessionStore, journalStore, stderr)
	case "checkpoint":
		return handleCheckpoint(args[1:], workingDir, stateDir, sessionStore, stdout, stderr)
	case "project-state":
		return handleProjectState(args[1:], workingDir, stateDir, stdout, stderr)
	case "hooks":
		return handleHooks(args[1:], workingDir, stateDir, sessionStore, stdin, stdout, stderr)
	case "agent-event":
		return handleAgentEvent(args[1:], workingDir, stateDir, sessionStore, stdout, stderr)
	case "restore":
		return handleCiRestore(args[1:], workingDir, stateDir, stdout)
	default:
		printUsage(stdout)
		return 1
	}
}

func handleSession(args []string, workingDir string, sessionStore *store.FileSessionStore, journalStore *store.FileInvocationJournalStore, stdout, stderr io.Writer) int {
	sub := "status"
	if len(args) > 0 {
		sub = args[0]
	}
	repoID := repoIDFromDir(workingDir)
	switch sub {
	case "start":
		id := gitid.NewWorkingTreeIdentity(workingDir)
		sourceState, err := id.ComputeSourceState(nil)
		if err != nil {
			fmt.Fprintln(stderr, "Failed computing source state:", err)
			return 1
		}
		absDir, _ := filepath.Abs(workingDir)
		wtID := strings.TrimPrefix(model.SHA256String(absDir), model.SHA256Prefix)[:16]
		baseCommit := strings.Repeat("0", 40)
		if sourceState.HeadCommitSHA != nil {
			baseCommit = *sourceState.HeadCommitSHA
		}
		sess := model.AgentSession{
			SchemaVersion: model.SchemaVersionV1,
			RepositoryID:  repoID,
			Namespace:     "default",
			SessionID:     "sess-" + model.NewUUIDv4(),
			WorktreeID:    wtID,
			BaseCommitSHA: baseCommit,
			SourceState:   sourceState,
			CreatedAt:     time.Now().UTC().Format(time.RFC3339Nano),
		}
		if err := sessionStore.SaveSession(sess); err != nil {
			fmt.Fprintln(stderr, "Failed saving session:", err)
			return 1
		}
		tree := ""
		if sourceState.GitTreeSHA != nil {
			tree = *sourceState.GitTreeSHA
		}
		fmt.Fprintf(stdout, "Started session %s (tree=%s)\n", sess.SessionID, tree)
		return 0

	case "status":
		latest, err := sessionStore.LatestSession(repoID)
		if err != nil || latest == nil {
			fmt.Fprintln(stdout, "No active session found.")
			return 0
		}
		invs, _ := journalStore.ListInvocations(latest.SessionID)
		fmt.Fprintf(stdout, "Session: %s (active=%v, invocations=%d)\n", latest.SessionID, latest.FinishedAt == nil, len(invs))
		for _, rec := range invs {
			fmt.Fprintf(stdout, "  #%d %s outcome=%s eligible=%v tasks=%d\n",
				rec.Invocation.Sequence, rec.Invocation.InvocationID, rec.Invocation.Outcome, rec.EligibleForCheckpoint, len(rec.Tasks))
		}
		return 0

	case "end":
		var sessionID string
		if len(args) > 1 {
			sessionID = args[1]
		} else if latest, _ := sessionStore.LatestSession(repoID); latest != nil {
			sessionID = latest.SessionID
		}
		if sessionID == "" {
			fmt.Fprintln(stdout, "No session to end.")
			return 1
		}
		sess, err := sessionStore.LoadSession(sessionID)
		if err != nil || sess == nil {
			fmt.Fprintf(stderr, "Session not found: %s\n", sessionID)
			return 1
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		sess.FinishedAt = &now
		if err := sessionStore.SaveSession(*sess); err != nil {
			fmt.Fprintln(stderr, "Failed ending session:", err)
			return 1
		}
		fmt.Fprintf(stdout, "Ended session %s\n", sessionID)
		return 0

	default:
		fmt.Fprintf(stdout, "Unknown session subcommand: %s\n", sub)
		return 1
	}
}

func handleRun(args []string, workingDir string, sessionStore *store.FileSessionStore, journalStore *store.FileInvocationJournalStore, stderr io.Writer) int {
	sepIdx := -1
	for i, a := range args {
		if a == "--" {
			sepIdx = i
			break
		}
	}
	var optTokens, cmdTokens []string
	if sepIdx >= 0 {
		optTokens = args[:sepIdx]
		cmdTokens = args[sepIdx+1:]
	} else {
		cmdTokens = args
	}
	if len(cmdTokens) == 0 {
		fmt.Fprintln(stderr, "Usage: agent-build-reuse run [--session <id>] -- <command...>")
		return 1
	}
	sessionID := resolveSessionID(optionValue(optTokens, "--session"), repoIDFromDir(workingDir), sessionStore)
	r := runner.NewInvocationRunner(workingDir, journalStore)
	res, err := r.Run(sessionID, cmdTokens, nil, true, true)
	if err != nil {
		fmt.Fprintln(stderr, "Invocation error:", err)
		return 1
	}
	return res.ExitCode
}

func handleCheckpoint(args []string, workingDir, stateDir string, sessionStore *store.FileSessionStore, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		return 1
	}
	sub := args[0]
	rest := args[1:]
	repoID := repoIDFromDir(workingDir)
	coord := checkpoint.NewCheckpointCoordinator(workingDir, stateDir)
	sessionID := resolveSessionID(optionValue(rest, "--session"), repoID, sessionStore)
	namespace := optionValueOr(rest, "--namespace", "default")
	requiredTasks := optionValues(rest, "--validate")
	staged := hasFlag(rest, "--staged")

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
		targetURL := optionValue(rest, "--target-cache")
		if targetURL == "" {
			fmt.Fprintln(stderr, "--target-cache <url> is required for checkpoint promote")
			return 1
		}
		mode := checkpoint.ModeFinalValidation
		switch optionValue(rest, "--mode") {
		case "session-all":
			mode = checkpoint.ModeSessionAllExperimental
		case "key-attributed":
			mode = checkpoint.ModeKeyAttributedOptIn
		}
		rep, err := coord.Promote(checkpoint.PromoteOptions{
			SessionID:            sessionID,
			RepositoryID:         repoID,
			Namespace:            namespace,
			RequiredTasks:        requiredTasks,
			TargetScopedCacheURL: targetURL,
			Mode:                 mode,
			GradleVersion:        optionValueOr(rest, "--gradle-version", "9.7.1"),
			DryRun:               hasFlag(rest, "--dry-run"),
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
		cpID := optionValue(rest, "--checkpoint")
		if cpID == "" {
			fmt.Fprintln(stderr, "--checkpoint <id> is required")
			return 1
		}
		commitRef := optionValueOr(rest, "--commit", "HEAD")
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

func handleProjectState(args []string, workingDir, stateDir string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		return 1
	}
	sub := args[0]
	rest := args[1:]
	repoID := optionValueOr(rest, "--repo", repoIDFromDir(workingDir))
	namespace := optionValueOr(rest, "--namespace", "default")
	remoteURL := optionValue(rest, "--remote")
	token := optionValue(rest, "--token")
	if token == "" {
		token = os.Getenv("AGENT_BUILD_REUSE_PRODUCER_TOKEN")
	}
	signingSecret := optionValue(rest, "--signing-secret")
	if signingSecret == "" {
		signingSecret = os.Getenv("AGENT_BUILD_REUSE_SIGNING_SECRET")
	}
	storeDir := optionValueOr(rest, "--store-dir", filepath.Join(stateDir, "store"))

	var blobStore store.BlobStore
	var manifestStore store.ManifestStore
	if strings.TrimSpace(remoteURL) != "" {
		remote, err := store.NewHttpRemoteCheckpointStore(remoteURL, repoID, namespace, token, signingSecret)
		if err != nil {
			fmt.Fprintln(stderr, "Invalid remote store config:", err)
			return 1
		}
		blobStore = remote
		manifestStore = remote
	} else {
		localStore := store.NewLocalFileStore(storeDir)
		blobStore = localStore
		manifestStore = localStore
	}
	adapter := projectstate.NewArchiveProjectStateAdapter(blobStore)
	compat := currentCompatibility(optionValueOr(rest, "--gradle-version", "9.7.1"))
	if v := optionValue(rest, "--java-major"); v != "" {
		compat.JavaMajorVersion = v
	}
	if v := optionValue(rest, "--java-vendor"); v != "" {
		compat.JavaVendor = v
	}
	if v := optionValue(rest, "--os-family"); v != "" {
		compat.OSFamily = v
	}
	if v := optionValue(rest, "--os-arch"); v != "" {
		compat.OSArch = v
	}

	switch sub {
	case "capture":
		profile := projectstate.ProfileOutputsOnly
		if optionValue(rest, "--profile") == projectstate.ProfileIncrementalExperimental {
			profile = projectstate.ProfileIncrementalExperimental
		}
		paths := optionValues(rest, "--path")
		if len(paths) == 0 {
			fmt.Fprintln(stderr, "At least one --path <relative-path> is required")
			return 1
		}
		if hasFlag(rest, "--quiesce") && profile == projectstate.ProfileIncrementalExperimental {
			stopped := projectstate.QuiesceGradleDaemons(workingDir)
			fmt.Fprintf(stdout, "Quiesced Gradle daemons before capture: stopped=%v\n", stopped)
		}
		rep, err := adapter.Capture(projectstate.CaptureRequest{
			WorkspaceDir:                          workingDir,
			Profile:                               profile,
			Compatibility:                         compat,
			AllowedLogicalPaths:                   paths,
			RequireQuiescedHistory:                !hasFlag(rest, "--skip-quiescence-check"),
			IncludeKotlinIncrementalInOutputsOnly: hasFlag(rest, "--include-kotlin-ic"),
		})
		if err != nil {
			fmt.Fprintln(stderr, "Capture failed:", err)
			return 1
		}
		fmt.Fprintf(stdout, "Captured %d artifact(s) profile=%s files=%d uncompressed=%dB compressed=%dB durationMs=%d\n",
			len(rep.Artifacts), profile, rep.TotalFiles, rep.TotalUncompressedBytes, rep.TotalCompressedBytes, rep.DurationMs)
		if len(rep.SkippedPaths) > 0 {
			fmt.Fprintf(stdout, "Skipped paths: %v\n", rep.SkippedPaths)
		}
		if hasFlag(rest, "--publish-checkpoint") {
			id := gitid.NewWorkingTreeIdentity(workingDir)
			srcState, err := id.ComputeSourceState(nil)
			if err != nil || srcState.GitTreeSHA == nil {
				fmt.Fprintln(stderr, "Failed computing source state for checkpoint publish:", err)
				return 1
			}
			cpID := optionValueOr(rest, "--checkpoint", "cp-"+(*srcState.GitTreeSHA)[:16])
			cp := model.Checkpoint{
				SchemaVersion:         model.SchemaVersionV1,
				CheckpointID:          cpID,
				RepositoryID:          repoID,
				Namespace:             namespace,
				SourceState:           srcState,
				SelectedInvocationIDs: []string{"cli-capture"},
				RequestedTaskCoverage: optionValues(rest, "--validate"),
				CacheEntries:          []model.CacheEntry{},
				StateArtifacts:        rep.Artifacts,
				TrustPolicy: model.TrustPolicy{
					ProducerType:            "trusted-agent",
					ProducerIdentity:        optionValueOr(rest, "--producer-identity", "remote-dev-agent"),
					AllowIncrementalHistory: profile == projectstate.ProfileIncrementalExperimental,
				},
				CreatedAt: time.Now().UTC().Format(time.RFC3339Nano),
			}
			cpDigest, err := manifestStore.PublishCheckpoint(cp)
			if err != nil {
				fmt.Fprintln(stderr, "Failed publishing checkpoint:", err)
				return 1
			}
			fmt.Fprintf(stdout, "Published checkpoint %s (digest=%s)\n", cpID, cpDigest)

			if bindRef := optionValue(rest, "--bind-commit"); bindRef != "" {
				commitSHA, err := id.RevParse(bindRef)
				if err != nil {
					fmt.Fprintln(stderr, "Failed resolving --bind-commit:", err)
					return 1
				}
				commitTree, err := id.ComputeCommitTreeSHA(bindRef)
				if err != nil {
					fmt.Fprintln(stderr, "Failed resolving commit tree:", err)
					return 1
				}
				if commitTree != *srcState.GitTreeSHA {
					fmt.Fprintf(stderr, "Refusing to bind commit %s: commit tree %s != working tree %s (commit changes first)\n", commitSHA, commitTree, *srcState.GitTreeSHA)
					return 1
				}
				binding, err := manifestStore.BindCommit(model.CommitBinding{
					SchemaVersion:    model.SchemaVersionV1,
					RepositoryID:     repoID,
					Namespace:        namespace,
					CommitSHA:        commitSHA,
					TreeSHA:          commitTree,
					CheckpointID:     cpID,
					CheckpointDigest: cpDigest,
					Revision:         1,
					PublishedAt:      time.Now().UTC().Format(time.RFC3339Nano),
				}, nil)
				if err != nil {
					fmt.Fprintln(stderr, "Failed binding commit:", err)
					return 1
				}
				fmt.Fprintf(stdout, "Bound commit %s (tree=%s) -> checkpoint %s\n", binding.CommitSHA, binding.TreeSHA, binding.CheckpointID)
			}
		}
		return 0

	case "inspect":
		cpID := optionValue(rest, "--checkpoint")
		if cpID == "" {
			return 1
		}
		cp, err := manifestStore.ReadCheckpoint(repoID, namespace, cpID)
		if err != nil || cp == nil {
			fmt.Fprintf(stderr, "Checkpoint not found: %s\n", cpID)
			return 1
		}
		fmt.Fprintf(stdout, "Checkpoint %s: %d state artifact(s)\n", cp.CheckpointID, len(cp.StateArtifacts))
		for _, art := range cp.StateArtifacts {
			fmt.Fprintf(stdout, "  %s kind=%s profile=%s size=%dB digest=%s\n", art.LogicalPath, art.Kind, art.Profile, art.SizeBytes, art.BlobDigest)
		}
		return 0

	case "restore":
		cpID := optionValue(rest, "--checkpoint")
		if cpID == "" {
			return 1
		}
		cp, err := manifestStore.ReadCheckpoint(repoID, namespace, cpID)
		if err != nil || cp == nil {
			fmt.Fprintf(stderr, "Checkpoint not found: %s\n", cpID)
			return 1
		}
		rep := adapter.Restore(projectstate.RestoreRequest{
			WorkspaceDir:             workingDir,
			Artifacts:                cp.StateArtifacts,
			CurrentCompatibility:     compat,
			AllowExperimentalHistory: hasFlag(rest, "--allow-experimental-history"),
		})
		fmt.Fprintf(stdout, "Restored %d/%d artifact(s) files=%d bytes=%dB durationMs=%d\n",
			len(rep.RestoredArtifacts), len(cp.StateArtifacts), rep.RestoredFiles, rep.RestoredBytes, rep.DurationMs)
		if len(rep.DeclinedReasons) > 0 {
			fmt.Fprintf(stdout, "Declined: %v\n", rep.DeclinedReasons)
		}
		return 0

	default:
		fmt.Fprintf(stderr, "Unknown project-state subcommand: %s\n", sub)
		return 1
	}
}

func handleHooks(args []string, workingDir, stateDir string, sessionStore *store.FileSessionStore, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		return 1
	}
	sub := args[0]
	rest := args[1:]
	repoID := repoIDFromDir(workingDir)
	namespace := optionValueOr(rest, "--namespace", "default")
	policy := hooks.PolicyBestEffort
	if hasFlag(rest, "--strict") {
		policy = hooks.PolicyStrict
	}
	mgr := hooks.NewGitHooksManager(workingDir, "agent-build-reuse")
	handlers := hooks.NewGitHookHandlers(workingDir, stateDir)
	sessionID := resolveSessionID(optionValue(rest, "--session"), repoID, sessionStore)

	switch sub {
	case "install":
		installed, err := mgr.Install(nil)
		if err != nil {
			fmt.Fprintln(stderr, "Failed installing hooks:", err)
			return 1
		}
		dir, _ := mgr.ResolveHooksDir()
		fmt.Fprintf(stdout, "Installed Git hooks in %s: %s\n", dir, strings.Join(installed, ", "))
		return 0

	case "uninstall":
		removed, err := mgr.Uninstall(nil)
		if err != nil {
			fmt.Fprintln(stderr, "Failed uninstalling hooks:", err)
			return 1
		}
		fmt.Fprintf(stdout, "Uninstalled Git hooks: %s\n", strings.Join(removed, ", "))
		return 0

	case "pre-commit":
		res := handlers.HandlePreCommit(sessionID, repoID, namespace, optionValues(rest, "--validate"), policy)
		fmt.Fprintf(stdout, "pre-commit: %s\n", res.Status)
		return res.ExitCode

	case "post-commit":
		res := handlers.HandlePostCommit(policy)
		fmt.Fprintf(stdout, "post-commit: %s\n", res.Status)
		return res.ExitCode

	case "pre-push":
		var lines []string
		if stdin != nil {
			sc := bufio.NewScanner(stdin)
			for sc.Scan() {
				lines = append(lines, sc.Text())
			}
		}
		updates := hooks.ParsePushStdinLines(lines)
		res := handlers.HandlePrePush(repoID, namespace, updates, policy)
		fmt.Fprintf(stdout, "pre-push: %s bound=%d declined=%v\n", res.Status, len(res.BoundCommits), res.DeclinedRefs)
		return res.ExitCode

	default:
		fmt.Fprintf(stderr, "Unknown hooks subcommand: %s\n", sub)
		return 1
	}
}

func handleAgentEvent(args []string, workingDir, stateDir string, sessionStore *store.FileSessionStore, stdout, stderr io.Writer) int {
	rt := "codex"
	switch strings.ToLower(optionValue(args, "--adapter")) {
	case "claude-code", "claude":
		rt = "claude_code"
	}
	evType := "STOP"
	switch strings.ToUpper(optionValue(args, "--event")) {
	case "SESSION_START":
		evType = "SESSION_START"
	case "POST_TOOL_USE":
		evType = "POST_TOOL_USE"
	case "SESSION_END":
		evType = "SESSION_END"
	}
	sessionID := resolveSessionID(optionValue(args, "--session"), repoIDFromDir(workingDir), sessionStore)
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

func handleCiRestore(args []string, workingDir, stateDir string, stdout io.Writer) int {
	repoID := optionValueOr(args, "--repo", repoIDFromDir(workingDir))
	namespace := optionValueOr(args, "--namespace", "default")
	commitRef := optionValueOr(args, "--commit", "HEAD")
	remoteURL := optionValue(args, "--remote")
	token := optionValue(args, "--token")
	if token == "" {
		token = os.Getenv("AGENT_BUILD_REUSE_CI_TOKEN")
	}
	signingSecret := optionValue(args, "--signing-secret")
	if signingSecret == "" {
		signingSecret = os.Getenv("AGENT_BUILD_REUSE_SIGNING_SECRET")
	}
	allowExperimental := hasFlag(args, "--allow-experimental-history")
	profile := projectstate.ProfileOutputsOnly
	if optionValue(args, "--profile") == projectstate.ProfileIncrementalExperimental {
		profile = projectstate.ProfileIncrementalExperimental
	}
	compat := currentCompatibility(optionValueOr(args, "--gradle-version", "9.7.1"))
	if javaMajor := optionValue(args, "--java-major"); javaMajor != "" {
		compat.JavaMajorVersion = javaMajor
	}
	if javaVendor := optionValue(args, "--java-vendor"); javaVendor != "" {
		compat.JavaVendor = javaVendor
	}
	if osFamily := optionValue(args, "--os-family"); osFamily != "" {
		compat.OSFamily = osFamily
	}
	if osArch := optionValue(args, "--os-arch"); osArch != "" {
		compat.OSArch = osArch
	}

	var costPolicy *restore.CostPolicy
	if expStr := optionValue(args, "--expected-savings-ms"); expStr != "" {
		if expVal, err := strconv.ParseInt(expStr, 10, 64); err == nil {
			minGain := int64(500)
			if minStr := optionValue(args, "--min-net-gain-ms"); minStr != "" {
				if v, err := strconv.ParseInt(minStr, 10, 64); err == nil {
					minGain = v
				}
			}
			costPolicy = restore.DefaultCostPolicy(expVal, minGain)
		}
	}

	var coord *restore.CiRestoreCoordinator
	if strings.TrimSpace(remoteURL) != "" {
		var err error
		coord, err = restore.ForRemote(workingDir, remoteURL, repoID, namespace, token, signingSecret)
		if err != nil {
			fmt.Fprintf(stdout, "CI restore: restored=false checkpoint= artifacts=0 reason=REMOTE_CONFIG_ERROR:%v fallback=true\n", err)
			return 0
		}
	} else {
		localStore := store.NewLocalFileStore(filepath.Join(stateDir, "store"))
		coord = restore.NewCiRestoreCoordinator(workingDir, localStore, localStore, localStore)
	}

	res := coord.RestoreForCheckedOutCommit(restore.CiRestoreOptions{
		RepositoryID:             repoID,
		Namespace:                namespace,
		CommitRef:                commitRef,
		Profile:                  profile,
		Compatibility:            compat,
		AllowExperimentalHistory: allowExperimental,
		CostPolicy:               costPolicy,
	})
	fmt.Fprintf(stdout, "CI restore: restored=%v checkpoint=%s artifacts=%d reason=%s fallback=%v\n",
		res.Restored, res.CheckpointID, res.RestoredArtifacts, res.Reason, res.FallbackToNormalBuild)
	// Fail-open in CI: missing/unavailable remote checkpoint falls back cleanly to normal Gradle build
	return 0
}

func currentCompatibility(gradleVersion string) model.CompatibilityRequirements {
	osFamily := runtime.GOOS
	if osFamily == "darwin" {
		osFamily = "mac"
	}
	osArch := runtime.GOARCH
	if osArch == "arm64" {
		osArch = "aarch64"
	}
	return model.CompatibilityRequirements{
		GradleVersion:    gradleVersion,
		JavaMajorVersion: detectJavaMajor(),
		JavaVendor:       "unknown",
		OSFamily:         osFamily,
		OSArch:           osArch,
		PluginVersions:   map[string]string{},
	}
}

func detectJavaMajor() string {
	out, err := exec.Command("java", "-version").CombinedOutput()
	if err != nil {
		return "21"
	}
	text := string(out)
	if idx := strings.Index(text, `version "`); idx >= 0 {
		rest := text[idx+len(`version "`):]
		if dot := strings.IndexAny(rest, `."`); dot > 0 {
			return rest[:dot]
		}
	}
	return "21"
}

func repoIDFromDir(dir string) string {
	name := filepath.Base(dir)
	if name == "" || name == "." || name == "/" {
		return "local-repo"
	}
	return name
}

func resolveSessionID(explicit, repoID string, ss *store.FileSessionStore) string {
	if explicit != "" {
		return explicit
	}
	if latest, err := ss.LatestSession(repoID); err == nil && latest != nil && latest.FinishedAt == nil {
		return latest.SessionID
	}
	return "default"
}

func optionValue(args []string, flag string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag {
			return args[i+1]
		}
	}
	return ""
}

func optionValueOr(args []string, flag, fallback string) string {
	if v := optionValue(args, flag); v != "" {
		return v
	}
	return fallback
}

func optionValues(args []string, flag string) []string {
	var vals []string
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag {
			vals = append(vals, args[i+1])
			i++
		}
	}
	return vals
}

func hasFlag(args []string, flag string) bool {
	for _, a := range args {
		if a == flag {
			return true
		}
	}
	return false
}

func printUsage(w io.Writer) {
	fmt.Fprintf(w, `agent-build-reuse %s (schema v%d)
Usage:
  agent-build-reuse session [start|status|end]
  agent-build-reuse run [--session <id>] -- ./gradlew ...
  agent-build-reuse checkpoint [create|inspect|promote|publish] [options]
  agent-build-reuse project-state [capture|inspect|restore] [options]
  agent-build-reuse hooks [install|uninstall|pre-commit|post-commit|pre-push] [options]
  agent-build-reuse agent-event --adapter [codex|claude-code] --event [STOP|...]
  agent-build-reuse restore --commit <sha> [--remote <url>] [--profile outputs-only]
  agent-build-reuse version
`, model.CLIVersion, model.SchemaVersionV1)
}
