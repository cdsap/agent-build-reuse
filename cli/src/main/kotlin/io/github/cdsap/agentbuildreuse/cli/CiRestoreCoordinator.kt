package io.github.cdsap.agentbuildreuse.cli

import io.github.cdsap.agentbuildreuse.core.identity.WorkingTreeIdentityImpl
import io.github.cdsap.agentbuildreuse.core.model.CompatibilityRequirements
import io.github.cdsap.agentbuildreuse.core.remote.HttpRemoteCheckpointStore
import io.github.cdsap.agentbuildreuse.core.remote.UnauthorizedStoreAccessException
import io.github.cdsap.agentbuildreuse.core.remote.UntrustedManifestException
import io.github.cdsap.agentbuildreuse.core.storage.BlobStore
import io.github.cdsap.agentbuildreuse.core.storage.CheckpointLookup
import io.github.cdsap.agentbuildreuse.core.storage.ManifestStore
import io.github.cdsap.agentbuildreuse.core.validation.CorruptedBlobException
import io.github.cdsap.agentbuildreuse.projectstate.ArchiveProjectStateAdapter
import io.github.cdsap.agentbuildreuse.projectstate.ProjectStateProfile
import io.github.cdsap.agentbuildreuse.projectstate.RestoreRequest
import java.io.File
import java.util.concurrent.TimeUnit

data class CiRestoreResult(
    val restored: Boolean,
    val fallbackToNormalBuild: Boolean,
    val checkpointId: String? = null,
    val restoredArtifactsCount: Int = 0,
    val declinedArtifacts: Map<String, String> = emptyMap(),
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
        allowExperimentalHistory: Boolean = false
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
        val report = adapter.restoreWithReport(
            RestoreRequest(
                workspaceDir = workspaceDir.toPath(),
                artifacts = eligibleArtifacts,
                currentCompatibility = compatibility,
                allowExperimentalHistory = allowExperimentalHistory && profile == ProjectStateProfile.INCREMENTAL_EXPERIMENTAL
            )
        )

        val restoredAny = report.outcome.restoredArtifacts.isNotEmpty() || eligibleArtifacts.isEmpty()
        return CiRestoreResult(
            restored = restoredAny,
            fallbackToNormalBuild = !restoredAny,
            checkpointId = checkpoint.checkpointId,
            restoredArtifactsCount = report.outcome.restoredArtifacts.size,
            declinedArtifacts = report.outcome.declinedReasons,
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
