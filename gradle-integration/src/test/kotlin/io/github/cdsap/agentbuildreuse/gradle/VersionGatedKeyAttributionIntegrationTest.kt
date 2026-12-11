package io.github.cdsap.agentbuildreuse.gradle

import com.sun.net.httpserver.HttpServer
import io.github.cdsap.agentbuildreuse.cli.CheckpointCoordinator
import io.github.cdsap.agentbuildreuse.core.checkpoint.FileTaskKeyObservationStore
import io.github.cdsap.agentbuildreuse.core.checkpoint.PromotionMode
import io.github.cdsap.agentbuildreuse.core.checkpoint.TaskKeyObservation
import io.github.cdsap.agentbuildreuse.core.identity.WorkingTreeIdentityImpl
import io.github.cdsap.agentbuildreuse.core.journal.InvocationRecord
import io.github.cdsap.agentbuildreuse.core.model.BuildInvocation
import io.github.cdsap.agentbuildreuse.core.model.CacheOrigin
import io.github.cdsap.agentbuildreuse.core.model.InvocationOutcome
import io.github.cdsap.agentbuildreuse.core.model.TaskExecution
import io.github.cdsap.agentbuildreuse.core.model.TaskOutcome
import io.github.cdsap.agentbuildreuse.core.model.ToolchainInfo
import org.gradle.testkit.runner.GradleRunner
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertFalse
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test
import org.junit.jupiter.api.io.TempDir
import java.io.File
import java.net.InetSocketAddress
import java.nio.file.Path
import java.time.Instant
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.atomic.AtomicInteger

class VersionGatedKeyAttributionIntegrationTest {

    @Test
    fun `version gate accepts Gradle 9_7_1 and rejects unsupported versions cleanly`() {
        assertTrue(VersionGatedBuildOpKeyAttribution.isSupportedGradleVersion("9.7.1"))
        assertFalse(VersionGatedBuildOpKeyAttribution.isSupportedGradleVersion("8.10.0"))
        assertFalse(VersionGatedBuildOpKeyAttribution.isSupportedGradleVersion("10.0.0"))
    }

    @Test
    fun `Gradle 9_7_1 settings plugin records real native cache key observations when keyAttribution is enabled`(@TempDir temp: Path) {
        val projectDir = temp.resolve("sample-proj").toFile()
        projectDir.mkdirs()
        File(projectDir, "settings.gradle.kts").writeText(
            """
            plugins {
                id("io.github.cdsap.agent-build-reuse")
            }
            rootProject.name = "key-attr-demo"
            """.trimIndent()
        )
        File(projectDir, "build.gradle.kts").writeText(
            """
            plugins { java }
            """.trimIndent()
        )
        val srcDir = File(projectDir, "src/main/java/demo").apply { mkdirs() }
        File(srcDir, "Hello.java").writeText("package demo; public class Hello { public static int v() { return 42; } }")

        val journalDir = temp.resolve("journal")
        val stagingDir = temp.resolve("staging")

        val result = GradleRunner.create()
            .withProjectDir(projectDir)
            .withPluginClasspath()
            .withArguments(
                ":compileJava",
                "--build-cache",
                "-PagentBuildReuse.sessionId=sess-attr",
                "-PagentBuildReuse.journalDir=${journalDir.toAbsolutePath()}",
                "-PagentBuildReuse.stagingCache.enabled=true",
                "-PagentBuildReuse.stagingCache.dir=${stagingDir.toAbsolutePath()}",
                "-PagentBuildReuse.keyAttribution.enabled=true"
            )
            .build()

        assertTrue(result.output.contains("BUILD SUCCESSFUL"))
        val observations = FileTaskKeyObservationStore(journalDir).readObservations("sess-attr")
        assertTrue(
            observations.any { it.taskPath == ":compileJava" && it.nativeKey.isNotBlank() },
            "Expected :compileJava native cache key observation, got: $observations"
        )
    }

    @Test
    fun `CheckpointCoordinator promotes directly on complete attributed coverage and falls back to fresh validation otherwise`(@TempDir temp: Path) {
        val repoDir = temp.resolve("repo").toFile()
        initGitRepo(repoDir)
        val coordinator = CheckpointCoordinator(repoDir)
        val sourceState = WorkingTreeIdentityImpl(repoDir).computeSourceState()

        // Seed staging store with 1 relevant key + 1 obsolete key
        coordinator.stagingStore.stageFromWriter("key-compile-final", CacheOrigin.LOCAL_AGENT, "inv-1") {
            it.write("compiled-payload".toByteArray())
        }
        coordinator.stagingStore.stageFromWriter("key-obsolete-iter1", CacheOrigin.LOCAL_AGENT, "inv-0") {
            it.write("old-payload".toByteArray())
        }

        coordinator.journalStore.saveInvocation(
            InvocationRecord(
                invocation = BuildInvocation(
                    invocationId = "inv-1",
                    sessionId = "sess-1",
                    sequence = 1,
                    sourceBefore = sourceState,
                    sourceAfter = sourceState,
                    requestedTasks = listOf(":compileJava"),
                    redactedArguments = listOf(":compileJava"),
                    toolchain = ToolchainInfo("9.7.1", "21", "Temurin", "linux", "amd64"),
                    outcome = InvocationOutcome.SUCCEEDED,
                    startedAt = Instant.now().toString(),
                    finishedAt = Instant.now().toString()
                ),
                completed = true,
                eligibleForCheckpoint = true,
                exitCode = 0,
                tasks = listOf(
                    TaskExecution(
                        invocationId = "inv-1",
                        buildIdentity = "repo",
                        taskPath = ":compileJava",
                        outcome = TaskOutcome.EXECUTED,
                        durationMs = 50L
                    )
                )
            )
        )

        coordinator.keyObservationStore.appendObservation(
            "sess-1",
            TaskKeyObservation(
                taskPath = ":compileJava",
                nativeKey = "key-compile-final",
                origin = CacheOrigin.LOCAL_AGENT,
                invocationSequence = 1L,
                sourceTreeSha = sourceState.gitTreeSha!!,
                provenance = "gradle-build-op:9.7.1"
            )
        )

        val uploaded = ConcurrentHashMap<String, ByteArray>()
        val cacheServer = HttpServer.create(InetSocketAddress("127.0.0.1", 0), 0).apply {
            createContext("/cache/") { ex ->
                val key = ex.requestURI.path.removePrefix("/cache/")
                when (ex.requestMethod) {
                    "PUT" -> {
                        uploaded[key] = ex.requestBody.readAllBytes()
                        ex.sendResponseHeaders(201, -1)
                    }
                    "GET" -> {
                        val data = uploaded[key]
                        if (data == null) {
                            ex.sendResponseHeaders(404, -1)
                        } else {
                            ex.sendResponseHeaders(200, data.size.toLong())
                            ex.responseBody.use { it.write(data) }
                        }
                    }
                    else -> ex.sendResponseHeaders(405, -1)
                }
                ex.close()
            }
            start()
        }
        val cacheUrl = "http://127.0.0.1:${cacheServer.address.port}/cache/"
        val fallbackRuns = AtomicInteger(0)

        try {
            // 1. Supported Gradle version + complete coverage -> fast direct promotion (0 validation builds, only 1 key uploaded)
            val direct = coordinator.promoteWithAttributedKeysOrFallback(
                sessionId = "sess-1",
                repositoryId = "cdsap/attr-demo",
                namespace = "default",
                gradleVersion = "9.7.1",
                requiredTasks = listOf(":compileJava"),
                targetScopedCacheUrl = cacheUrl,
                validationRunner = { _, _, _ ->
                    fallbackRuns.incrementAndGet()
                    0
                }
            )
            assertTrue(direct.success)
            assertEquals(PromotionMode.KEY_ATTRIBUTED_OPT_IN, direct.mode)
            assertEquals(0, fallbackRuns.get(), "Fresh validation runner must not execute on complete attributed coverage")
            assertEquals(setOf("key-compile-final"), uploaded.keys)

            // 2. Unsupported Gradle version -> automatic fallback to ABR-06 fresh-workspace validation!
            val fallback = coordinator.promoteWithAttributedKeysOrFallback(
                sessionId = "sess-1",
                repositoryId = "cdsap/attr-demo",
                namespace = "default",
                gradleVersion = "8.10.0",
                requiredTasks = listOf(":compileJava"),
                targetScopedCacheUrl = cacheUrl,
                validationRunner = { _, _, _ ->
                    fallbackRuns.incrementAndGet()
                    0
                }
            )
            assertTrue(fallback.success)
            assertEquals(PromotionMode.FINAL_VALIDATION, fallback.mode)
            assertEquals(1, fallbackRuns.get(), "Unsupported Gradle version must trigger ABR-06 fresh validation fallback")
        } finally {
            cacheServer.stop(0)
        }
    }

    private fun initGitRepo(repo: File) {
        repo.mkdirs()
        runGit(repo, "init")
        runGit(repo, "config", "user.email", "test@example.com")
        runGit(repo, "config", "user.name", "Test")
        File(repo, "Hello.java").writeText("class Hello {}\n")
        runGit(repo, "add", "Hello.java")
        runGit(repo, "commit", "-m", "init")
    }

    private fun runGit(dir: File, vararg args: String): String {
        val p = ProcessBuilder(listOf("git") + args).directory(dir).redirectErrorStream(true).start()
        val out = p.inputStream.bufferedReader().readText()
        assertEquals(0, p.waitFor(), "git failed: $out")
        return out
    }
}
