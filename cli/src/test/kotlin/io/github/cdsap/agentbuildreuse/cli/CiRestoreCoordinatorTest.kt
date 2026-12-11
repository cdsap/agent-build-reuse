package io.github.cdsap.agentbuildreuse.cli

import io.github.cdsap.agentbuildreuse.core.identity.WorkingTreeIdentityImpl
import io.github.cdsap.agentbuildreuse.core.model.Checkpoint
import io.github.cdsap.agentbuildreuse.core.model.CommitBinding
import io.github.cdsap.agentbuildreuse.core.model.CompatibilityRequirements
import io.github.cdsap.agentbuildreuse.core.model.TrustPolicy
import io.github.cdsap.agentbuildreuse.core.remote.HttpRemoteCheckpointStore
import io.github.cdsap.agentbuildreuse.core.remote.ScopedHttpCheckpointServer
import io.github.cdsap.agentbuildreuse.core.remote.ScopedToken
import io.github.cdsap.agentbuildreuse.core.remote.TokenRole
import io.github.cdsap.agentbuildreuse.projectstate.ArchiveProjectStateAdapter
import io.github.cdsap.agentbuildreuse.projectstate.CaptureRequest
import io.github.cdsap.agentbuildreuse.projectstate.ProjectStateProfile
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertFalse
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test
import org.junit.jupiter.api.io.TempDir
import java.io.File
import java.nio.file.Files
import java.nio.file.Path
import java.time.Instant

class CiRestoreCoordinatorTest {

    private fun compat() = CompatibilityRequirements(
        gradleVersion = "9.7.1",
        javaMajorVersion = "17",
        javaVendor = "Temurin",
        osFamily = "linux",
        osArch = "amd64"
    )

    @Test
    fun `restores signed checkpoint in fresh CI checkout, rejects synthetic merge tree mismatch, and fails open on network loss`(@TempDir temp: Path) {
        val repoId = "cdsap/ci-demo"
        val signingSecret = "ci-secret"
        val prodToken = ScopedToken("prod", "agent", repoId, "default", setOf(TokenRole.PRODUCER_WRITE, TokenRole.PROMOTER_BIND))
        val ciToken = ScopedToken("ci", "gha-runner", repoId, "default", setOf(TokenRole.CI_READ))

        val producerDir = temp.resolve("producer-repo").toFile()
        initGitRepo(producerDir, "v1")
        Files.createDirectories(producerDir.toPath().resolve("app/build/libs"))
        Files.writeString(producerDir.toPath().resolve("app/build/libs/app.jar"), "trusted-jar-bytes")

        val server = ScopedHttpCheckpointServer(temp.resolve("remote-data"), listOf(prodToken, ciToken), signingSecret)
        val remoteUrl = server.baseUrl
        try {
            val remoteProd = HttpRemoteCheckpointStore(remoteUrl, repoId, "default", prodToken.token, signingSecret)
            val sourceState = WorkingTreeIdentityImpl(producerDir).computeSourceState()
            val commitSha = runGit(producerDir, "rev-parse", "HEAD").trim()

            // Producer captures outputs-only artifacts directly into remote blob store and publishes signed checkpoint
            val artifacts = ArchiveProjectStateAdapter(remoteProd).capture(
                CaptureRequest(producerDir.toPath(), ProjectStateProfile.OUTPUTS_ONLY, compat(), listOf("app/build/libs"))
            )
            val cp = Checkpoint(
                checkpointId = "cp-ci-1",
                repositoryId = repoId,
                namespace = "default",
                sourceState = sourceState,
                selectedInvocationIds = listOf("inv-1"),
                requestedTaskCoverage = listOf(":app:assemble"),
                stateArtifacts = artifacts,
                trustPolicy = TrustPolicy(producerIdentity = "agent"),
                createdAt = Instant.now().toString()
            )
            val cpDigest = remoteProd.publishCheckpoint(cp)
            remoteProd.bindCommit(
                CommitBinding(
                    repositoryId = repoId,
                    namespace = "default",
                    commitSha = commitSha,
                    treeSha = sourceState.gitTreeSha!!,
                    checkpointId = cp.checkpointId,
                    checkpointDigest = cpDigest,
                    revision = 1,
                    publishedAt = Instant.now().toString()
                )
            )

            // 1. Fresh CI checkout with matching tree restores cleanly using read-only CI token!
            val ciDir = temp.resolve("ci-checkout").toFile()
            runGit(temp.toFile(), "clone", producerDir.absolutePath, ciDir.absolutePath)
            val ciCoord = CiRestoreCoordinator.forRemote(ciDir, remoteUrl, repoId, "default", ciToken.token, signingSecret)
            val ok = ciCoord.restoreForCheckedOutCommit(
                repositoryId = repoId,
                commitRef = "HEAD",
                profile = ProjectStateProfile.OUTPUTS_ONLY,
                compatibility = compat()
            )
            assertTrue(ok.restored)
            assertFalse(ok.fallbackToNormalBuild)
            assertEquals(1, ok.restoredArtifactsCount)
            assertEquals("trusted-jar-bytes", Files.readString(ciDir.toPath().resolve("app/build/libs/app.jar")))

            // 2. Synthetic PR merge commit with a different tree falls back cleanly to normal CI!
            File(ciDir, "Extra.txt").writeText("merge-change\n")
            runGit(ciDir, "add", "Extra.txt")
            runGit(ciDir, "config", "user.email", "ci@example.com")
            runGit(ciDir, "config", "user.name", "CI")
            runGit(ciDir, "commit", "-m", "synthetic merge")
            val mergeRes = ciCoord.restoreForCheckedOutCommit(
                repositoryId = repoId,
                commitRef = "HEAD",
                profile = ProjectStateProfile.OUTPUTS_ONLY,
                compatibility = compat()
            )
            assertFalse(mergeRes.restored)
            assertTrue(mergeRes.fallbackToNormalBuild)
            assertEquals("NO_CHECKPOINT_BINDING", mergeRes.reason)

            // 3. Stop server -> network loss fails open cleanly to normal CI!
            server.close()
            val offlineRes = ciCoord.restoreForCheckedOutCommit(
                repositoryId = repoId,
                commitRef = commitSha,
                profile = ProjectStateProfile.OUTPUTS_ONLY,
                compatibility = compat()
            )
            assertFalse(offlineRes.restored)
            assertTrue(offlineRes.fallbackToNormalBuild)
            assertTrue(offlineRes.reason.startsWith("REMOTE_STORE_UNAVAILABLE"))
        } finally {
            server.close()
        }
    }

    @Test
    fun `skips all remote blob downloads before HTTP GET when experimental history workspace path mismatches`(@TempDir temp: Path) {
        val repoId = "cdsap/path-guard-demo"
        val signingSecret = "path-secret"
        val prodToken = ScopedToken("prod", "agent", repoId, "default", setOf(TokenRole.PRODUCER_WRITE, TokenRole.PROMOTER_BIND))
        val ciToken = ScopedToken("ci", "gha-runner", repoId, "default", setOf(TokenRole.CI_READ))

        val producerDir = temp.resolve("producer-same-path").toFile()
        initGitRepo(producerDir, "v1")
        Files.createDirectories(producerDir.toPath().resolve("app/build/libs"))
        Files.writeString(producerDir.toPath().resolve("app/build/libs/app.jar"), "jar-bytes")
        val histDir = producerDir.toPath().resolve(".gradle/9.7.1/executionHistory")
        Files.createDirectories(histDir)
        Files.writeString(histDir.resolve("executionHistory.bin"), "hist-bytes")
        Files.write(histDir.resolve("executionHistory.lock"), ByteArray(17) { 1 })

        val server = ScopedHttpCheckpointServer(temp.resolve("remote-data"), listOf(prodToken, ciToken), signingSecret)
        try {
            val remoteProd = HttpRemoteCheckpointStore(server.baseUrl, repoId, "default", prodToken.token, signingSecret)
            val sourceState = WorkingTreeIdentityImpl(producerDir).computeSourceState()
            val commitSha = runGit(producerDir, "rev-parse", "HEAD").trim()

            val artifacts = ArchiveProjectStateAdapter(remoteProd).capture(
                CaptureRequest(
                    workspaceDir = producerDir.toPath(),
                    profile = ProjectStateProfile.INCREMENTAL_EXPERIMENTAL,
                    compatibility = compat(),
                    allowedLogicalPaths = listOf("app/build/libs", ".gradle/9.7.1/executionHistory")
                )
            )
            assertEquals(2, artifacts.size)

            val cp = Checkpoint(
                checkpointId = "cp-path-1",
                repositoryId = repoId,
                namespace = "default",
                sourceState = sourceState,
                selectedInvocationIds = listOf("inv-1"),
                requestedTaskCoverage = listOf(":app:assemble"),
                stateArtifacts = artifacts,
                trustPolicy = TrustPolicy(producerIdentity = "agent"),
                createdAt = Instant.now().toString()
            )
            val cpDigest = remoteProd.publishCheckpoint(cp)
            remoteProd.bindCommit(
                CommitBinding(
                    repositoryId = repoId,
                    namespace = "default",
                    commitSha = commitSha,
                    treeSha = sourceState.gitTreeSha!!,
                    checkpointId = cp.checkpointId,
                    checkpointDigest = cpDigest,
                    revision = 1,
                    publishedAt = Instant.now().toString()
                )
            )

            // Clone into a DIFFERENT workspace path
            val diffCiDir = temp.resolve("ci-different-checkout-path").toFile()
            runGit(temp.toFile(), "clone", producerDir.absolutePath, diffCiDir.absolutePath)

            val ciCoord = CiRestoreCoordinator.forRemote(diffCiDir, server.baseUrl, repoId, "default", ciToken.token, signingSecret)
            val res = ciCoord.restoreForCheckedOutCommit(
                repositoryId = repoId,
                commitRef = "HEAD",
                profile = ProjectStateProfile.INCREMENTAL_EXPERIMENTAL,
                compatibility = compat(),
                allowExperimentalHistory = true
            )

            assertFalse(res.restored)
            assertTrue(res.fallbackToNormalBuild)
            assertEquals("WORKSPACE_PATH_MISMATCH_SKIPPED_BEFORE_DOWNLOAD", res.reason)
            assertEquals("INCOMPATIBLE_WORKSPACE_PATH", res.skippedBeforeDownload[".gradle/9.7.1/executionHistory"])
            assertEquals("SKIPPED_DUE_TO_HISTORY_WORKSPACE_PATH_MISMATCH", res.skippedBeforeDownload["app/build/libs"])

            // Crucial ABR-15 assertion: ZERO GET /v1/blobs/ requests were sent by CI!
            val blobGets = server.auditLog.filter { it.method == "GET" && it.path.contains("/blobs/") }
            assertTrue(blobGets.isEmpty(), "Expected zero remote blob downloads on workspace path mismatch, got: $blobGets")
        } finally {
            server.close()
        }
    }

    @Test
    fun `skips remote restore before downloading when SelectiveRestoreEstimator predicts negative net gain`(@TempDir temp: Path) {
        val repoId = "cdsap/cost-gate-demo"
        val signingSecret = "cost-secret"
        val prodToken = ScopedToken("prod", "agent", repoId, "default", setOf(TokenRole.PRODUCER_WRITE, TokenRole.PROMOTER_BIND))
        val ciToken = ScopedToken("ci", "gha-runner", repoId, "default", setOf(TokenRole.CI_READ))

        val producerDir = temp.resolve("producer-cost").toFile()
        initGitRepo(producerDir, "v1")
        Files.createDirectories(producerDir.toPath().resolve("app/build/libs"))
        Files.write(producerDir.toPath().resolve("app/build/libs/app.jar"), ByteArray(256 * 1024) { it.toByte() })

        val server = ScopedHttpCheckpointServer(temp.resolve("remote-cost-data"), listOf(prodToken, ciToken), signingSecret)
        try {
            val remoteProd = HttpRemoteCheckpointStore(server.baseUrl, repoId, "default", prodToken.token, signingSecret)
            val sourceState = WorkingTreeIdentityImpl(producerDir).computeSourceState()
            val commitSha = runGit(producerDir, "rev-parse", "HEAD").trim()

            val artifacts = ArchiveProjectStateAdapter(remoteProd).capture(
                CaptureRequest(producerDir.toPath(), ProjectStateProfile.OUTPUTS_ONLY, compat(), listOf("app/build/libs"))
            )
            val cp = Checkpoint(
                checkpointId = "cp-cost-1",
                repositoryId = repoId,
                namespace = "default",
                sourceState = sourceState,
                selectedInvocationIds = listOf("inv-1"),
                requestedTaskCoverage = listOf(":app:assemble"),
                stateArtifacts = artifacts,
                trustPolicy = TrustPolicy(producerIdentity = "agent"),
                createdAt = Instant.now().toString()
            )
            val cpDigest = remoteProd.publishCheckpoint(cp)
            remoteProd.bindCommit(
                CommitBinding(
                    repositoryId = repoId,
                    namespace = "default",
                    commitSha = commitSha,
                    treeSha = sourceState.gitTreeSha!!,
                    checkpointId = cp.checkpointId,
                    checkpointDigest = cpDigest,
                    revision = 1,
                    publishedAt = Instant.now().toString()
                )
            )

            val ciDir = temp.resolve("ci-cost").toFile()
            runGit(temp.toFile(), "clone", producerDir.absolutePath, ciDir.absolutePath)
            val ciCoord = CiRestoreCoordinator.forRemote(ciDir, server.baseUrl, repoId, "default", ciToken.token, signingSecret)

            // 1. Small expected savings (200ms) < threshold (500ms) -> skipped BEFORE any blob GETs!
            val skipped = ciCoord.restoreForCheckedOutCommit(
                repositoryId = repoId,
                commitRef = "HEAD",
                profile = ProjectStateProfile.OUTPUTS_ONLY,
                compatibility = compat(),
                costPolicy = RestoreCostPolicy(measuredCriticalPathAvoidedMs = 200L, minNetGainMs = 500L)
            )
            assertFalse(skipped.restored)
            assertTrue(skipped.fallbackToNormalBuild)
            assertTrue(skipped.reason.startsWith("COST_BENEFIT_SKIPPED"))
            assertTrue(skipped.costEstimate != null)
            assertTrue(
                server.auditLog.none { it.method == "GET" && it.path.contains("/blobs/") },
                "Zero blob GETs expected when cost/benefit estimator skips restore"
            )

            // 2. Large expected critical-path savings (10s) -> proceeds and restores cleanly
            val restored = ciCoord.restoreForCheckedOutCommit(
                repositoryId = repoId,
                commitRef = "HEAD",
                profile = ProjectStateProfile.OUTPUTS_ONLY,
                compatibility = compat(),
                costPolicy = RestoreCostPolicy(measuredCriticalPathAvoidedMs = 10_000L, minNetGainMs = 500L)
            )
            assertTrue(restored.restored)
            assertEquals(1, restored.restoredArtifactsCount)
            assertTrue(restored.costEstimate != null && restored.costEstimate.netGainMs >= 500L)
        } finally {
            server.close()
        }
    }

    private fun initGitRepo(repo: File, content: String) {
        repo.mkdirs()
        runGit(repo, "init")
        runGit(repo, "config", "user.email", "test@example.com")
        runGit(repo, "config", "user.name", "Test")
        File(repo, "App.txt").writeText(content)
        runGit(repo, "add", "App.txt")
        runGit(repo, "commit", "-m", "init")
    }

    private fun runGit(dir: File, vararg args: String): String {
        val p = ProcessBuilder(listOf("git") + args).directory(dir).redirectErrorStream(true).start()
        val out = p.inputStream.bufferedReader().readText()
        assertEquals(0, p.waitFor(), "git ${args.joinToString(" ")} failed: $out")
        return out
    }
}
