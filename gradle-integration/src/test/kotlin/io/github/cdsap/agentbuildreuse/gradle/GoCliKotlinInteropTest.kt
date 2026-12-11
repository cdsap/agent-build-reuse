package io.github.cdsap.agentbuildreuse.gradle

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
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test
import org.junit.jupiter.api.io.TempDir
import java.io.File
import java.nio.file.Files
import java.nio.file.Path
import java.time.Instant

/**
 * Cross-language interoperability test verifying that the native Go `agent-build-reuse` CLI binary
 * communicates seamlessly with the Kotlin `ScopedHttpCheckpointServer` (canonical JSON, SHA-256
 * blobs, HMAC-SHA256 `X-ABR-Signature` provenance verification, and ZIP archive restore).
 */
class GoCliKotlinInteropTest {

    @Test
    fun `native Go CLI restores HMAC-signed checkpoint published by Kotlin producer`(@TempDir temp: Path) {
        val repoRoot = resolveRepoRoot()
        val goCliDir = repoRoot.resolve("cli")
        assertTrue(Files.isRegularFile(goCliDir.resolve("go.mod")), "Go CLI module must exist at $goCliDir")

        // Build native Go binary into temp directory
        val goBin = temp.resolve("agent-build-reuse").toAbsolutePath()
        val buildProc = ProcessBuilder("go", "build", "-o", goBin.toString(), "./cmd/agent-build-reuse")
            .directory(goCliDir.toFile())
            .redirectErrorStream(true)
            .start()
        val buildOut = buildProc.inputStream.bufferedReader().readText()
        assertEquals(0, buildProc.waitFor(), "go build failed:\n$buildOut")

        val repoId = "cdsap/go-kotlin-interop"
        val signingSecret = "interop-hmac-secret"
        val prodToken = ScopedToken("prod-interop", "kotlin-producer", repoId, "default", setOf(TokenRole.PRODUCER_WRITE, TokenRole.PROMOTER_BIND))
        val ciToken = ScopedToken("ci-interop", "go-ci-cli", repoId, "default", setOf(TokenRole.CI_READ))

        val producerDir = temp.resolve("producer").toFile()
        initGitRepo(producerDir, "v1-interop\n")
        Files.createDirectories(producerDir.toPath().resolve("app/build/libs"))
        Files.writeString(producerDir.toPath().resolve("app/build/libs/app.jar"), "kotlin-published-jar-payload")

        val compat = CompatibilityRequirements(
            gradleVersion = "9.7.1",
            javaMajorVersion = "21",
            javaVendor = "Temurin",
            osFamily = "linux",
            osArch = "amd64"
        )

        val server = ScopedHttpCheckpointServer(temp.resolve("remote-store"), listOf(prodToken, ciToken), signingSecret)
        try {
            val kotlinProd = HttpRemoteCheckpointStore(server.baseUrl, repoId, "default", prodToken.token, signingSecret)
            val sourceState = WorkingTreeIdentityImpl(producerDir).computeSourceState()
            val commitSha = runGit(producerDir, "rev-parse", "HEAD").trim()

            val artifacts = ArchiveProjectStateAdapter(kotlinProd).capture(
                CaptureRequest(producerDir.toPath(), ProjectStateProfile.OUTPUTS_ONLY, compat, listOf("app/build/libs"))
            )
            val cp = Checkpoint(
                checkpointId = "cp-interop-1",
                repositoryId = repoId,
                namespace = "default",
                sourceState = sourceState,
                selectedInvocationIds = listOf("inv-1"),
                requestedTaskCoverage = listOf(":app:assemble"),
                stateArtifacts = artifacts,
                trustPolicy = TrustPolicy(producerIdentity = "kotlin-producer"),
                createdAt = Instant.now().toString()
            )
            val cpDigest = kotlinProd.publishCheckpoint(cp)
            kotlinProd.bindCommit(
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

            // Fresh CI checkout restored using the NATIVE GO CLI binary!
            val ciDir = temp.resolve("ci-go-checkout").toFile()
            runGit(temp.toFile(), "clone", producerDir.absolutePath, ciDir.absolutePath)

            val cliProc = ProcessBuilder(
                goBin.toString(),
                "restore",
                "--repo", repoId,
                "--namespace", "default",
                "--commit", "HEAD",
                "--remote", server.baseUrl,
                "--token", ciToken.token,
                "--signing-secret", signingSecret,
                "--profile", "outputs-only",
                "--gradle-version", "9.7.1",
                "--java-major", "21",
                "--java-vendor", "Temurin",
                "--os-family", "linux",
                "--os-arch", "amd64"
            ).directory(ciDir).redirectErrorStream(true).start()
            val cliOut = cliProc.inputStream.bufferedReader().readText()
            assertEquals(0, cliProc.waitFor(), "Go CLI restore failed:\n$cliOut")
            assertTrue(cliOut.contains("restored=true"), "Expected Go CLI restore success, got:\n$cliOut")
            assertTrue(cliOut.contains("reason=RESTORED_OK"), "Expected RESTORED_OK, got:\n$cliOut")
            assertEquals(
                "kotlin-published-jar-payload",
                Files.readString(ciDir.toPath().resolve("app/build/libs/app.jar"))
            )
        } finally {
            server.close()
        }
    }

    private fun resolveRepoRoot(): Path {
        var dir = Path.of(System.getProperty("user.dir")).toAbsolutePath()
        while (dir.parent != null && !Files.isRegularFile(dir.resolve("settings.gradle.kts"))) {
            dir = dir.parent
        }
        return dir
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
