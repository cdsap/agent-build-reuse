package main

import (
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/cdsap/agent-build-reuse/cli/internal/cli"
	"github.com/cdsap/agent-build-reuse/cli/internal/gitid"
	"github.com/cdsap/agent-build-reuse/cli/internal/projectstate"
	"github.com/cdsap/agent-build-reuse/cli/internal/restore"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

func handleCiRestore(args []string, workingDir, stateDir string, stdout io.Writer) int {
	repoID := cli.FlagValueOr(args, "--repo", cli.RepoIDFromDir(workingDir))
	namespace := cli.FlagValueOr(args, "--namespace", "default")
	commitRef := cli.FlagValueOr(args, "--commit", "HEAD")
	remoteURL := cli.FlagValue(args, "--remote")
	token := cli.ResolveToken(args, "--token", "AGENT_BUILD_REUSE_CI_TOKEN")
	signingSecret := cli.ResolveToken(args, "--signing-public-key", "AGENT_BUILD_REUSE_SIGNING_PUBLIC_KEY")
	if signingSecret == "" {
		signingSecret = cli.ResolveToken(args, "--signing-secret", "AGENT_BUILD_REUSE_SIGNING_SECRET")
	}
	allowExperimental := cli.HasFlag(args, "--allow-experimental-history")
	profile := projectstate.ProfileOutputsOnly
	if cli.FlagValue(args, "--profile") == projectstate.ProfileIncrementalExperimental {
		profile = projectstate.ProfileIncrementalExperimental
	}
	compat := cli.CurrentCompatibility(args)

	var costPolicy *restore.CostPolicy
	if expStr := cli.FlagValue(args, "--expected-savings-ms"); expStr != "" {
		if expVal, err := strconv.ParseInt(expStr, 10, 64); err == nil {
			minGain := int64(500)
			if minStr := cli.FlagValue(args, "--min-net-gain-ms"); minStr != "" {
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
	var localCASCache *store.CachingBlobStore
	if casDir := strings.TrimSpace(cli.FlagValue(args, "--local-cas-dir")); casDir != "" {
		var maxBytes int64
		if mbStr := cli.FlagValue(args, "--local-cas-max-bytes"); mbStr != "" {
			if v, err := strconv.ParseInt(mbStr, 10, 64); err == nil && v > 0 {
				maxBytes = v
			}
		}
		localCASCache = store.NewCachingBlobStore(coord.BlobStore, casDir, maxBytes)
		coord.BlobStore = localCASCache
	}

	pathPrefixes := cli.FlagValues(args, "--path-prefix")
	if pathsFile := cli.FlagValue(args, "--paths-file"); pathsFile != "" {
		if filePaths, err := projectstate.ReadPathsFile(pathsFile); err == nil {
			pathPrefixes = append(pathPrefixes, filePaths...)
		}
	}
	fallbackAncestors := 0
	if faStr := cli.FlagValue(args, "--fallback-ancestors"); faStr != "" {
		if v, err := strconv.Atoi(faStr); err == nil && v > 0 {
			fallbackAncestors = v
		}
	}
	fallbackCommits := cli.FlagValues(args, "--fallback-commit")
	onPathMismatch := strings.ToLower(cli.FlagValueOr(args, "--on-path-mismatch", "fail"))
	downgradeOnPathMismatch := onPathMismatch == "downgrade-outputs-only" || onPathMismatch == "outputs-only"

	if cli.HasFlag(args, "--normalize-git-mtimes") || compat.BuildSystem == "xcode" || compat.BuildSystem == "swiftpm" || compat.BuildSystem == "rust" || compat.BuildSystem == "ninja" || compat.BuildSystem == "cmake" || compat.BuildSystem == "go" {
		if n, err := gitid.NormalizeGitMtimes(workingDir); err == nil {
			fmt.Fprintf(stdout, "Normalized Git tracked file mtimes: %d file(s)\n", n)
		}
	}

	res := coord.RestoreForCheckedOutCommit(restore.CiRestoreOptions{
		RepositoryID:                        repoID,
		Namespace:                           namespace,
		CommitRef:                           commitRef,
		Profile:                             profile,
		Compatibility:                       compat,
		AllowExperimentalHistory:            allowExperimental,
		FallbackToOutputsOnlyOnPathMismatch: downgradeOnPathMismatch,
		FallbackAncestors:                   fallbackAncestors,
		FallbackCommitRefs:                  fallbackCommits,
		IncludePathPrefixes:                 pathPrefixes,
		CostPolicy:                          costPolicy,
	})
	if localCASCache != nil {
		_, _, _ = localCASCache.Prune()
	}
	fmt.Fprintf(stdout, "CI restore: restored=%v checkpoint=%s matchMode=%s matchedCommit=%s artifacts=%d downgraded=%v reason=%s fallback=%v\n",
		res.Restored, res.CheckpointID, res.MatchMode, res.MatchedCommitSHA, res.RestoredArtifacts, res.DowngradedToOutputsOnly, res.Reason, res.FallbackToNormalBuild)
	if len(res.DeclinedArtifacts) > 0 {
		fmt.Fprintf(stdout, "CI restore declined: %v\n", res.DeclinedArtifacts)
	}
	// Fail-open in CI: missing/unavailable remote checkpoint falls back cleanly to normal Gradle build
	return 0
}
