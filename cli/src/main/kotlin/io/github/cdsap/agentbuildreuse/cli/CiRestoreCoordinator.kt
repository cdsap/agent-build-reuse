package io.github.cdsap.agentbuildreuse.cli

import io.github.cdsap.agentbuildreuse.core.digest.Digests
import io.github.cdsap.agentbuildreuse.core.identity.WorkingTreeIdentityImpl
import io.github.cdsap.agentbuildreuse.core.model.CompatibilityRequirements
import io.github.cdsap.agentbuildreuse.core.model.StateArtifactKind
import io.github.cdsap.agentbuildreuse.core.remote.HttpRemoteCheckpointStore
import io.github.cdsap.agentbuildreuse.core.remote.UnauthorizedStoreAccessException
import io.github.cdsap.agentbuildreuse.core.remote.UntrustedManifestException
import io.github.cdsap.agentbuildreuse.core.storage.BlobStore
import io.github.cdsap.agentbuildreuse.core.storage.CheckpointLookup
import io.github.cdsap.agentbuildreuse.core.storage.ManifestStore
import io.github.cdsap.agentbuildreuse.core.validation.CorruptedBlobException
import io.github.cdsap.agentbuildreuse.projectstate.ArchiveProjectStateAdapter
import io.github.cdsap.agentbuildreuse.projectstate.CostBenefitEstimate
import io.github.cdsap.agentbuildreuse.projectstate.ProjectStateProfile
import io.github.cdsap.agentbuildreuse.projectstate.RestoreRecommendation
import io.github.cdsap.agentbuildreuse.projectstate.RestoreRequest
import io.github.cdsap.agentbuildreuse.projectstate.SelectiveRestoreEstimator
import java.io.File
import java.util.concurrent.TimeUnit

data class RestoreCostPolicy(
    val effectiveThroughputBytesPerSec: Long = 20L * 1024L * 1024L,
    val verifyAndUnpackMsPerMb: Long = 80L,
    val measuredCriticalPathAvoidedMs: Long,
    val dependencyClosureCoherent: Boolean = true,
    val minNetGainMs: Long = 500L
)

data class CiRestoreResult(
    val restored: Boolean,
    val fallbackToNormalBuild: Boolean,
    val checkpointId: String? = null,
    val restoredArtifactsCount: Int = 0,
    val declinedArtifacts: Map<String, String> = emptyMap(),
    val skippedBeforeDownload: Map<String, String> = emptyMap(),
    val costEstimate: CostBenefitEstimate? = null,
    val reason: String
)

/**
 * Resolves a checked-out CI commit/tree against a local or remote checkpoint store, validates
 * exact source tree & external inputs (protecting against synthetic PR merge commits), and restores
 * approved project-state profiles before Gradle starts.
 */
class CiRestoreCoordinator(
    private val workspaceDir: File,
    private val blobStore: BlobStore,
    private val manifestStore: ManifestStore,
    private val lookup: CheckpointLookup
) {
    fun restoreForCheckedOutCommit(
        repositoryId: String,
        namespace: String = "default",
        commitRef: String = "HEAD",
        profile: ProjectStateProfile = ProjectStateProfile.OUTPUTS_ONLY,
        compatibility: CompatibilityRequirements,
        externalInputs: Map<String, String> = emptyMap(),
        allowExperimentalHistory: Boolean = false,
        fallbackToOutputsOnlyOnPathMismatch: Boolean = false,
        costPolicy: RestoreCostPolicy? = null
    ): CiRestoreResult {
        val identity = WorkingTreeIdentityImpl(workspaceDir)
        val checkedOutCommit = try {
            runGit(listOf("rev-parse", commitRef)).trim()
        } catch (e: Exception) {
            return CiRestoreResult(false, true, reason = "GIT_COMMIT_UNRESOLVABLE: ${e.message}")
        }
        val checkedOutState = try {
            identity.computeSourceState(externalInputs)
        } catch (e: Exception) {
            return CiRestoreResult(false, true, reason = "SOURCE_IDENTITY_UNAVAILABLE: ${e.message}")
        }
        val checkedOutTree = checkedOutState.gitTreeSha
            ?: return CiRestoreResult(false, true, reason = "MISSING_TREE_SHA")

        val binding = try {
            lookup.findByCommit(repositoryId, namespace, checkedOutCommit)
                ?: lookup.findByTree(repositoryId, namespace, checkedOutTree)
        } catch (e: UnauthorizedStoreAccessException) {
            return CiRestoreResult(false, true, reason = "UNAUTHORIZED_STORE_ACCESS: ${e.message}")
        } catch (e: Exception) {
            return CiRestoreResult(false, true, reason = "REMOTE_STORE_UNAVAILABLE: ${e.message}")
        } ?: return CiRestoreResult(false, true, reason = "NO_CHECKPOINT_BINDING")

        // Protect against synthetic PR merge commits whose tree differs from the validated checkpoint tree
        if (binding.treeSha != checkedOutTree) {
            return CiRestoreResult(
                restored = false,
                fallbackToNormalBuild = true,
                checkpointId = binding.checkpointId,
                reason = "SYNTHETIC_MERGE_TREE_MISMATCH: checkedOut=$checkedOutTree bound=${binding.treeSha}"
            )
        }

        val checkpoint = try {
            manifestStore.readCheckpoint(repositoryId, namespace, binding.checkpointId)
        } catch (e: UntrustedManifestException) {
            return CiRestoreResult(false, true, binding.checkpointId, reason = "UNTRUSTED_MANIFEST: ${e.message}")
        } catch (e: CorruptedBlobException) {
            return CiRestoreResult(false, true, binding.checkpointId, reason = "CORRUPTED_MANIFEST: ${e.message}")
        } catch (e: Exception) {
            return CiRestoreResult(false, true, binding.checkpointId, reason = "CHECKPOINT_READ_FAILED: ${e.message}")
        } ?: return CiRestoreResult(false, true, binding.checkpointId, reason = "CHECKPOINT_MANIFEST_MISSING")

        if (checkpoint.sourceState.gitTreeSha != checkedOutTree ||
            checkpoint.sourceState.externalInputsDigest != checkedOutState.externalInputsDigest
        ) {
            return CiRestoreResult(
                restored = false,
                fallbackToNormalBuild = true,
                checkpointId = checkpoint.checkpointId,
                reason = "SOURCE_OR_EXTERNAL_INPUT_MISMATCH"
            )
        }

        val eligibleArtifacts = checkpoint.stateArtifacts.filter { art ->
            when (profile) {
                ProjectStateProfile.OUTPUTS_ONLY -> art.profile == ProjectStateProfile.OUTPUTS_ONLY.id
                ProjectStateProfile.INCREMENTAL_EXPERIMENTAL -> true
            }
        }
        val adapter = ArchiveProjectStateAdapter(blobStore)
        val effectiveAllowExperimental = allowExperimentalHistory && profile == ProjectStateProfile.INCREMENTAL_EXPERIMENTAL
        val currentWorkspaceDigest = Digests.sha256(workspaceDir.toPath().toAbsolutePath().normalize().toString())

        // Pre-download compatibility & workspace-path check (ABR-15): never download blobs that will be rejected.
        val skippedBeforeDownload = linkedMapOf<String, String>()
        val compatibleArtifacts = mutableListOf<io.github.cdsap.agentbuildreuse.core.model.StateArtifact>()
        var historyPathMismatch = false

        for (artifact in eligibleArtifacts) {
            val compatFailure = adapter.checkCompatibility(
                artifact = artifact,
                current = compatibility,
                currentWorkspaceDigest = currentWorkspaceDigest,
                allowExperimentalHistory = effectiveAllowExperimental
            )
            if (compatFailure != null) {
                skippedBeforeDownload[artifact.logicalPath] = compatFailure
                if (compatFailure == "INCOMPATIBLE_WORKSPACE_PATH" &&
                    artifact.kind == StateArtifactKind.INCREMENTAL_HISTORY_ARCHIVE
                ) {
                    historyPathMismatch = true
                }
            } else {
                compatibleArtifacts += artifact
            }
        }

        // In INCREMENTAL_EXPERIMENTAL mode, ABR-02/ABR-13 showed diff-path restore regresses wall time (-10.7%).
        // Skip all blob downloads cleanly and let Gradle use native HTTP Build Cache instead.
        if (historyPathMismatch && !fallbackToOutputsOnlyOnPathMismatch) {
            compatibleArtifacts.forEach { art ->
                skippedBeforeDownload[art.logicalPath] = "SKIPPED_DUE_TO_HISTORY_WORKSPACE_PATH_MISMATCH"
            }
            return CiRestoreResult(
                restored = false,
                fallbackToNormalBuild = true,
                checkpointId = checkpoint.checkpointId,
                restoredArtifactsCount = 0,
                declinedArtifacts = skippedBeforeDownload,
                skippedBeforeDownload = skippedBeforeDownload,
                reason = "WORKSPACE_PATH_MISMATCH_SKIPPED_BEFORE_DOWNLOAD"
            )
        }

        if (compatibleArtifacts.isEmpty() && eligibleArtifacts.isNotEmpty()) {
            return CiRestoreResult(
                restored = false,
                fallbackToNormalBuild = true,
                checkpointId = checkpoint.checkpointId,
                restoredArtifactsCount = 0,
                declinedArtifacts = skippedBeforeDownload,
                skippedBeforeDownload = skippedBeforeDownload,
                reason = "ALL_ARTIFACTS_INCOMPATIBLE_BEFORE_DOWNLOAD"
            )
        }

        // ABR-16: Optional critical-path cost/benefit gate evaluated BEFORE downloading any blobs.
        val costEstimate = if (costPolicy != null && compatibleArtifacts.isNotEmpty()) {
            val totalTransferBytes = compatibleArtifacts.sumOf { it.sizeBytes }
            val mbUnits = ((totalTransferBytes + (1024L * 1024L - 1L)) / (1024L * 1024L)).coerceAtLeast(1L)
            val estimate = SelectiveRestoreEstimator.evaluate(
                transferBytes = totalTransferBytes,
                effectiveThroughputBytesPerSec = costPolicy.effectiveThroughputBytesPerSec,
                verifyAndUnpackMs = mbUnits * costPolicy.verifyAndUnpackMsPerMb,
                measuredCriticalPathAvoidedMs = costPolicy.measuredCriticalPathAvoidedMs,
                dependencyClosureCoherent = costPolicy.dependencyClosureCoherent,
                minNetGainMs = costPolicy.minNetGainMs
            )
            if (estimate.recommendation == RestoreRecommendation.SKIP_RESTORE_USE_NORMAL_BUILD) {
                compatibleArtifacts.forEach { art ->
                    skippedBeforeDownload[art.logicalPath] = "COST_BENEFIT_SKIPPED: ${estimate.reason}"
                }
                return CiRestoreResult(
                    restored = false,
                    fallbackToNormalBuild = true,
                    checkpointId = checkpoint.checkpointId,
                    restoredArtifactsCount = 0,
                    declinedArtifacts = skippedBeforeDownload,
                    skippedBeforeDownload = skippedBeforeDownload,
                    costEstimate = estimate,
                    reason = "COST_BENEFIT_SKIPPED: ${estimate.reason}"
                )
            }
            estimate
        } else {
            null
        }

        val report = adapter.restoreWithReport(
            RestoreRequest(
                workspaceDir = workspaceDir.toPath(),
                artifacts = compatibleArtifacts,
                currentCompatibility = compatibility,
                allowExperimentalHistory = effectiveAllowExperimental
            )
        )

        val allDeclined = linkedMapOf<String, String>().apply {
            putAll(skippedBeforeDownload)
            putAll(report.outcome.declinedReasons)
        }
        val restoredAny = report.outcome.restoredArtifacts.isNotEmpty() || eligibleArtifacts.isEmpty()
        return CiRestoreResult(
            restored = restoredAny,
            fallbackToNormalBuild = !restoredAny,
            checkpointId = checkpoint.checkpointId,
            restoredArtifactsCount = report.outcome.restoredArtifacts.size,
            declinedArtifacts = allDeclined,
            skippedBeforeDownload = skippedBeforeDownload,
            costEstimate = costEstimate,
            reason = if (restoredAny) "RESTORED_OK" else "ALL_ARTIFACTS_DECLINED"
        )
    }

    private fun runGit(args: List<String>): String {
        val p = ProcessBuilder(listOf("git") + args).directory(workspaceDir).redirectErrorStream(true).start()
        val out = p.inputStream.bufferedReader().readText()
        if (!p.waitFor(15, TimeUnit.SECONDS) || p.exitValue() != 0) {
            throw RuntimeException("git ${args.joinToString(" ")} failed: $out")
        }
        return out
    }

    companion object {
        fun forRemote(
            workspaceDir: File,
            remoteUrl: String,
            repositoryId: String,
            namespace: String,
            bearerToken: String,
            signingSecret: String? = null
        ): CiRestoreCoordinator {
            val remote = HttpRemoteCheckpointStore(
                baseUrl = remoteUrl,
                repositoryId = repositoryId,
                namespace = namespace,
                bearerToken = bearerToken,
                signingSecret = signingSecret
            )
            return CiRestoreCoordinator(workspaceDir, remote, remote, remote)
        }
    }
}
