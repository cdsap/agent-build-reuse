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
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

func handleProjectState(args []string, workingDir, stateDir string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		return 1
	}
	sub, rest := args[0], args[1:]
	repoID := cli.FlagValueOr(rest, "--repo", cli.RepoIDFromDir(workingDir))
	namespace := cli.FlagValueOr(rest, "--namespace", "default")
	remoteURL := cli.FlagValue(rest, "--remote")
	token := cli.ResolveToken(rest, "--token", "AGENT_BUILD_REUSE_PRODUCER_TOKEN")
	signingSecret := cli.ResolveToken(rest, "--signing-private-key", "AGENT_BUILD_REUSE_SIGNING_PRIVATE_KEY")
	if signingSecret == "" {
		signingSecret = cli.ResolveToken(rest, "--signing-public-key", "AGENT_BUILD_REUSE_SIGNING_PUBLIC_KEY")
	}
	if signingSecret == "" {
		signingSecret = cli.ResolveToken(rest, "--signing-secret", "AGENT_BUILD_REUSE_SIGNING_SECRET")
	}
	storeDir := cli.FlagValueOr(rest, "--store-dir", filepath.Join(stateDir, "store"))

	var blobStore store.BlobStore
	var manifestStore store.ManifestStore
	if strings.TrimSpace(remoteURL) != "" {
		remote, err := store.OpenRemoteStore(remoteURL, repoID, namespace, token, signingSecret)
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
	compat := cli.CurrentCompatibility(rest)

	switch sub {
	case "capture":
		profile := projectstate.ProfileOutputsOnly
		if cli.FlagValue(rest, "--profile") == projectstate.ProfileIncrementalExperimental {
			profile = projectstate.ProfileIncrementalExperimental
		}
		transport := strings.ToLower(cli.FlagValueOr(rest, "--transport", "archive"))
		if transport != "archive" && transport != "cas" {
			fmt.Fprintf(stderr, "Unsupported --transport %q (expected archive or cas)\n", transport)
			return 1
		}
		paths := cli.FlagValues(rest, "--path")
		if pathsFile := cli.FlagValue(rest, "--paths-file"); pathsFile != "" {
			filePaths, err := projectstate.ReadPathsFile(pathsFile)
			if err != nil {
				fmt.Fprintln(stderr, "Failed reading --paths-file:", err)
				return 1
			}
			paths = append(paths, filePaths...)
		}
		if cli.HasFlag(rest, "--auto-discover-gradle") {
			explicitVer := cli.FlagValue(rest, "--gradle-version")
			discovered, detectedVer, err := projectstate.DiscoverGradlePaths(workingDir, profile, explicitVer)
			if err != nil {
				fmt.Fprintln(stderr, "Failed auto-discovering Gradle paths:", err)
				return 1
			}
			if explicitVer == "" && detectedVer != "" {
				compat.GradleVersion = detectedVer
			}
			paths = append(paths, discovered...)
		}
		if cli.HasFlag(rest, "--auto-discover-swiftpm") {
			discovered, err := projectstate.DiscoverSwiftPMPaths(workingDir)
			if err != nil {
				fmt.Fprintln(stderr, "Failed auto-discovering SwiftPM paths:", err)
				return 1
			}
			if !cli.HasFlag(rest, "--skip-quiescence-check") {
				if err := projectstate.CheckXcodeQuiescence(filepath.Join(workingDir, ".build")); err != nil {
					fmt.Fprintln(stderr, "SwiftPM quiescence check failed:", err)
					return 1
				}
			}
			paths = append(paths, discovered...)
		}
		if cli.HasFlag(rest, "--auto-discover-xcode") {
			ddRel := cli.FlagValueOr(rest, "--derived-data-path", ".abr-derived-data")
			includeCompCache := cli.HasFlag(rest, "--include-compilation-cache")
			discovered, err := projectstate.DiscoverXcodePathsWithOptions(workingDir, ddRel, includeCompCache)
			if err != nil {
				fmt.Fprintln(stderr, "Failed auto-discovering Xcode DerivedData paths:", err)
				return 1
			}
			if !cli.HasFlag(rest, "--skip-quiescence-check") {
				if err := projectstate.CheckXcodeQuiescence(filepath.Join(workingDir, filepath.FromSlash(ddRel))); err != nil {
					fmt.Fprintln(stderr, "Xcode quiescence check failed:", err)
					return 1
				}
			}
			paths = append(paths, discovered...)
		}
		if cli.HasFlag(rest, "--auto-discover-rust") {
			targetRel := cli.FlagValueOr(rest, "--target-dir", "target")
			discovered, err := projectstate.DiscoverRustPaths(workingDir, targetRel)
			if err != nil {
				fmt.Fprintln(stderr, "Failed auto-discovering Rust Cargo target paths:", err)
				return 1
			}
			paths = append(paths, discovered...)
		}
		if cli.HasFlag(rest, "--auto-discover-ninja") {
			buildRel := cli.FlagValueOr(rest, "--build-dir", "build")
			discovered, err := projectstate.DiscoverNinjaPaths(workingDir, buildRel)
			if err != nil {
				fmt.Fprintln(stderr, "Failed auto-discovering CMake/Ninja build paths:", err)
				return 1
			}
			paths = append(paths, discovered...)
		}
		for _, ecosystem := range []string{"go", "node"} {
			if !cli.HasFlag(rest, "--auto-discover-"+ecosystem) {
				continue
			}
			var discovered []string
			var err error
			if ecosystem == "go" {
				discovered, err = projectstate.DiscoverGoPaths(workingDir, cli.FlagValue(rest, "--go-cache-dir"))
			} else {
				discovered, err = projectstate.DiscoverNodePaths(workingDir)
			}
			if err != nil {
				fmt.Fprintf(stderr, "Failed discovering %s paths: %v\n", ecosystem, err)
				return 1
			}
			paths = append(paths, discovered...)
		}
		if len(paths) == 0 {
			fmt.Fprintln(stderr, "At least one --path <relative-path>, --paths-file <file>, --auto-discover-gradle, --auto-discover-swiftpm, --auto-discover-xcode, --auto-discover-rust, --auto-discover-ninja, --auto-discover-go, or --auto-discover-node is required")
			return 1
		}
		if cli.HasFlag(rest, "--quiesce") && profile == projectstate.ProfileIncrementalExperimental {
			stopped := projectstate.QuiesceGradleDaemons(workingDir)
			fmt.Fprintf(stdout, "Quiesced Gradle daemons before capture: stopped=%v\n", stopped)
		}
		if cli.HasFlag(rest, "--normalize-git-mtimes") {
			if n, err := gitid.NormalizeGitMtimes(workingDir); err == nil {
				fmt.Fprintf(stdout, "Normalized Git tracked file mtimes: %d file(s)\n", n)
			}
		}
		compressionMode, ok := projectstate.NormalizeCompressionMode(cli.FlagValue(rest, "--compression"))
		if !ok {
			fmt.Fprintf(stderr, "Unsupported --compression %q (expected auto, fast, or none)\n", cli.FlagValue(rest, "--compression"))
			return 1
		}
		capReq := projectstate.CaptureRequest{
			WorkspaceDir:                          workingDir,
			Profile:                               profile,
			Compatibility:                         compat,
			AllowedLogicalPaths:                   paths,
			RequireQuiescedHistory:                !cli.HasFlag(rest, "--skip-quiescence-check"),
			IncludeKotlinIncrementalInOutputsOnly: cli.HasFlag(rest, "--include-kotlin-ic"),
			PreserveMtimes:                        cli.HasFlag(rest, "--preserve-mtimes"),
			Compression:                           compressionMode,
		}
		var rep projectstate.CaptureReport
		if transport == "cas" {
			casRep, err := projectstate.NewContentAddressedAdapter(blobStore).Capture(capReq)
			if err != nil {
				fmt.Fprintln(stderr, "Capture failed:", err)
				return 1
			}
			rep = casRep.CaptureReport
			fmt.Fprintf(stdout, "Captured %d artifact(s) transport=cas profile=%s files=%d uncompressed=%dB uploadedBlobs=%d dedupBlobs=%d uploadedBytes=%dB dedupBytes=%dB durationMs=%d\n",
				len(rep.Artifacts), profile, rep.TotalFiles, rep.TotalUncompressedBytes,
				casRep.UploadedBlobs, casRep.DeduplicatedBlobs, casRep.UploadedBytes, casRep.DeduplicatedBytes, rep.DurationMs)
		} else {
			bundleShards := 0
			if bsStr := cli.FlagValue(rest, "--bundle-shards"); bsStr != "" {
				if v, err := strconv.Atoi(bsStr); err == nil && v > 0 {
					bundleShards = v
				}
			}
			var err error
			if bundleShards > 0 {
				rep, err = projectstate.NewArchiveProjectStateAdapter(blobStore).CaptureSharded(capReq, bundleShards)
			} else {
				rep, err = projectstate.NewArchiveProjectStateAdapter(blobStore).Capture(capReq)
			}
			if err != nil {
				fmt.Fprintln(stderr, "Capture failed:", err)
				return 1
			}
			fmt.Fprintf(stdout, "Captured %d artifact(s) profile=%s files=%d uncompressed=%dB compressed=%dB durationMs=%d\n",
				len(rep.Artifacts), profile, rep.TotalFiles, rep.TotalUncompressedBytes, rep.TotalCompressedBytes, rep.DurationMs)
		}
		if len(rep.SkippedPaths) > 0 {
			fmt.Fprintf(stdout, "Skipped paths: %v\n", rep.SkippedPaths)
		}
		if cli.HasFlag(rest, "--publish-checkpoint") {
			pubRes, err := projectstate.PublishCapturedCheckpoint(manifestStore, projectstate.PublishOptions{
				WorkspaceDir:          workingDir,
				RepositoryID:          repoID,
				Namespace:             namespace,
				Profile:               profile,
				CheckpointID:          cli.FlagValue(rest, "--checkpoint"),
				ProducerIdentity:      cli.FlagValue(rest, "--producer-identity"),
				RequestedTaskCoverage: cli.FlagValues(rest, "--validate"),
				Artifacts:             rep.Artifacts,
				BindCommitRef:         cli.FlagValue(rest, "--bind-commit"),
			})
			if err != nil {
				fmt.Fprintln(stderr, "Publish failed:", err)
				return 1
			}
			fmt.Fprintf(stdout, "Published checkpoint %s (digest=%s)\n", pubRes.CheckpointID, pubRes.CheckpointDigest)
			if pubRes.Binding != nil {
				fmt.Fprintf(stdout, "Bound commit %s (tree=%s) -> checkpoint %s\n", pubRes.Binding.CommitSHA, pubRes.Binding.TreeSHA, pubRes.Binding.CheckpointID)
			}
		}
		return 0

	case "inspect":
		cpID := cli.FlagValue(rest, "--checkpoint")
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
		cpID := cli.FlagValue(rest, "--checkpoint")
		if cpID == "" {
			return 1
		}
		cp, err := manifestStore.ReadCheckpoint(repoID, namespace, cpID)
		if err != nil || cp == nil {
			fmt.Fprintf(stderr, "Checkpoint not found: %s\n", cpID)
			return 1
		}
		allowExp := cli.HasFlag(rest, "--allow-experimental-history")
		prefixes := cli.FlagValues(rest, "--path-prefix")
		if pathsFile := cli.FlagValue(rest, "--paths-file"); pathsFile != "" {
			filePaths, err := projectstate.ReadPathsFile(pathsFile)
			if err != nil {
				fmt.Fprintln(stderr, "Failed reading --paths-file:", err)
				return 1
			}
			prefixes = append(prefixes, filePaths...)
		}
		restoreBlobStore := blobStore
		var localCASCache *store.CachingBlobStore
		if casDir := strings.TrimSpace(cli.FlagValue(rest, "--local-cas-dir")); casDir != "" {
			var maxBytes int64
			if mbStr := cli.FlagValue(rest, "--local-cas-max-bytes"); mbStr != "" {
				if v, err := strconv.ParseInt(mbStr, 10, 64); err == nil && v > 0 {
					maxBytes = v
				}
			}
			localCASCache = store.NewCachingBlobStore(blobStore, casDir, maxBytes)
			restoreBlobStore = localCASCache
		}
		selectedArts, filteredOut := projectstate.FilterArtifactsByPrefixes(cp.StateArtifacts, prefixes, allowExp)
		rep := projectstate.RestoreMixed(restoreBlobStore, projectstate.RestoreRequest{
			WorkspaceDir:             workingDir,
			Artifacts:                selectedArts,
			CurrentCompatibility:     compat,
			AllowExperimentalHistory: allowExp,
		})
		if localCASCache != nil {
			_, _, _ = localCASCache.Prune()
		}
		fmt.Fprintf(stdout, "Restored %d/%d artifact(s) filtered=%d files=%d bytes=%dB durationMs=%d\n",
			len(rep.RestoredArtifacts), len(cp.StateArtifacts), len(filteredOut), rep.RestoredFiles, rep.RestoredBytes, rep.DurationMs)
		if len(rep.DeclinedReasons) > 0 {
			fmt.Fprintf(stdout, "Declined: %v\n", rep.DeclinedReasons)
		}
		return 0

	default:
		fmt.Fprintf(stderr, "Unknown project-state subcommand: %s\n", sub)
		return 1
	}
}
