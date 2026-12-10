package io.github.cdsap.agentbuildreuse.gradle

import com.sun.net.httpserver.HttpServer
import io.github.cdsap.agentbuildreuse.core.cache.StagingCacheStore
import io.github.cdsap.agentbuildreuse.core.checkpoint.HttpCachePromoter
import io.github.cdsap.agentbuildreuse.core.checkpoint.PromotionMode
import io.github.cdsap.agentbuildreuse.core.digest.Digests
import io.github.cdsap.agentbuildreuse.core.journal.ActiveInvocationPointer
import io.github.cdsap.agentbuildreuse.core.journal.FileInvocationJournalStore
import io.github.cdsap.agentbuildreuse.core.model.SourceState
import io.github.cdsap.agentbuildreuse.core.storage.LocalFileStore
import org.gradle.testkit.runner.GradleRunner
import org.gradle.testkit.runner.TaskOutcome
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test
import org.junit.jupiter.api.io.TempDir
import java.net.InetSocketAddress
import java.nio.file.Files
import java.nio.file.Path
import java.time.Instant
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.atomic.AtomicInteger

class CheckpointPromotionEndToEndTest {

    @Test
    fun `three agent iterations promote iter1 unchanged module and iter3 final module while excluding obsolete entries`(@TempDir temp: Path) {
        val promotedRemoteEntries = ConcurrentHashMap<String, ByteArray>()
        val putCount = AtomicInteger(0)
        val server = HttpServer.create(InetSocketAddress("127.0.0.1", 0), 0)
        server.createContext("/cache/") { exchange ->
            val key = exchange.requestURI.path.removePrefix("/cache/")
            when (exchange.requestMethod) {
                "GET" -> {
                    val data = promotedRemoteEntries[key]
                    if (data == null) exchange.sendResponseHeaders(404, -1)
                    else {
                        exchange.sendResponseHeaders(200, data.size.toLong())
                        exchange.responseBody.use { it.write(data) }
                    }
                }
                "PUT" -> {
                    promotedRemoteEntries[key] = exchange.requestBody.readAllBytes()
                    putCount.incrementAndGet()
                    exchange.sendResponseHeaders(201, -1)
                }
                else -> exchange.sendResponseHeaders(405, -1)
            }
            exchange.close()
        }
        server.start()

        try {
            val remoteCacheUrl = "http://127.0.0.1:${server.address.port}/cache/"
            val agentDir = temp.resolve("agent-repo")
            val stagingDir = temp.resolve("staging")
            val journalDir = temp.resolve("journal")
            val storeDir = temp.resolve("checkpoint-store")

            createTwoModuleJavaProject(agentDir, withPlugin = true, modAVersion = "A-v1", modBVersion = "B-iter1")

            // Iteration 1: compiles both :modA and :modB -> stages keys, ZERO remote PUTs
            runAgentBuild(agentDir, stagingDir, journalDir, "sess-3iter", "iter-1")
            val afterIter1Keys = StagingCacheStore(stagingDir).listEntries().map { it.nativeKey }.toSet()
            assertTrue(afterIter1Keys.size >= 2, "Expected at least 2 staged entries (:modA and :modB) after iter 1")
            assertEquals(0, putCount.get())

            // Iteration 2: edits ONLY :modB -> :modA stays UP-TO-DATE, :modB stages a new key
            writeModB(agentDir, "B-iter2-obsolete")
            runAgentBuild(agentDir, stagingDir, journalDir, "sess-3iter", "iter-2")
            val afterIter2Keys = StagingCacheStore(stagingDir).listEntries().map { it.nativeKey }.toSet()
            val iter2NewKeys = afterIter2Keys - afterIter1Keys
            assertEquals(1, iter2NewKeys.size, "Expected exactly 1 new staged key for iter-2 :modB")
            assertEquals(0, putCount.get())

            // Iteration 3 (final): edits ONLY :modB again -> stages final :modB key, still ZERO remote PUTs
            writeModB(agentDir, "B-iter3-final")
            runAgentBuild(agentDir, stagingDir, journalDir, "sess-3iter", "iter-3")
            val afterIter3Keys = StagingCacheStore(stagingDir).listEntries().map { it.nativeKey }.toSet()
            val iter3NewKeys = afterIter3Keys - afterIter2Keys
            assertEquals(1, iter3NewKeys.size, "Expected exactly 1 new staged key for iter-3 final :modB")
            assertEquals(0, putCount.get(), "Zero remote writes during all 3 agent iterations")

            // Fresh-workspace final validation: clean workspace with final source (A-v1 + B-iter3-final),
            // empty outputs/history, reading from staging cache
            val freshValidationDir = temp.resolve("fresh-validation")
            createTwoModuleJavaProject(freshValidationDir, withPlugin = true, modAVersion = "A-v1", modBVersion = "B-iter3-final")
            val valResult = runAgentBuild(freshValidationDir, stagingDir, journalDir, "sess-3iter-val", "val-final")
            assertEquals(TaskOutcome.FROM_CACHE, valResult.task(":modA:compileJava")?.outcome)
            assertEquals(TaskOutcome.FROM_CACHE, valResult.task(":modB:compileJava")?.outcome)

            val journalStore = FileInvocationJournalStore(journalDir)
            val valEvents = journalStore.readCacheEvents("sess-3iter-val", "val-final")

            val promoter = HttpCachePromoter(StagingCacheStore(stagingDir), LocalFileStore(storeDir))
            val plan = promoter.planPromotion(PromotionMode.FINAL_VALIDATION, valEvents)
            val selectedKeys = plan.selectedEntries.map { it.nativeKey }.toSet()

            // Iter-1 unchanged :modA entry IS promoted; iter-3 final :modB entry IS promoted;
            // obsolete iter-1 and iter-2 :modB entries are EXCLUDED!
            assertTrue(selectedKeys.any { it in afterIter1Keys }, "Earlier iter-1 entry (:modA) must be promoted")
            assertTrue(selectedKeys.containsAll(iter3NewKeys), "Final iter-3 entry (:modB) must be promoted")
            assertTrue(plan.excludedObsoleteKeys.containsAll(iter2NewKeys), "Obsolete iter-2 :modB entry must be excluded")
            assertTrue(plan.excludedObsoleteKeys.size >= 2, "At least 2 obsolete :modB entries (iter-1 and iter-2) must be excluded")

            val report = promoter.promote(
                plan = plan,
                targetScopedCacheUrl = remoteCacheUrl,
                repositoryId = "cdsap/two-mod",
                namespace = "default",
                sourceState = SourceState(
                    gitTreeSha = "d".repeat(40),
                    headCommitSha = "d".repeat(40),
                    externalInputsDigest = Digests.sha256("none")
                ),
                selectedInvocationIds = listOf("iter-3"),
                requiredTasks = listOf(":modA:compileJava", ":modB:compileJava"),
                producerIdentity = "agent-ci"
            )
            assertTrue(report.success)
            assertEquals(selectedKeys.size, report.uploadedCount)
            assertEquals(selectedKeys.size, promotedRemoteEntries.size)

            // Fresh unmodified standard Gradle consumer gets FROM-CACHE hits for BOTH modules!
            val ciDir = temp.resolve("fresh-ci-consumer")
            createTwoModuleJavaProject(
                ciDir,
                withPlugin = false,
                modAVersion = "A-v1",
                modBVersion = "B-iter3-final",
                httpCacheUrl = remoteCacheUrl
            )
            val ciBuild = GradleRunner.create()
                .withProjectDir(ciDir.toFile())
                .withArguments(":modA:compileJava", ":modB:compileJava", "--build-cache")
                .build()
            assertEquals(TaskOutcome.FROM_CACHE, ciBuild.task(":modA:compileJava")?.outcome)
            assertEquals(TaskOutcome.FROM_CACHE, ciBuild.task(":modB:compileJava")?.outcome)
        } finally {
            server.stop(0)
        }
    }

    private fun runAgentBuild(
        projectDir: Path,
        stagingDir: Path,
        journalDir: Path,
        sessionId: String,
        invocationId: String
    ) = run {
        val journalStore = FileInvocationJournalStore(journalDir)
        journalStore.writeActiveInvocation(
            ActiveInvocationPointer(sessionId = sessionId, invocationId = invocationId, createdAt = Instant.now().toString())
        )
        try {
            GradleRunner.create()
                .withProjectDir(projectDir.toFile())
                .withPluginClasspath()
                .withArguments(
                    ":modA:compileJava",
                    ":modB:compileJava",
                    "--build-cache",
                    "-PagentBuildReuse.stagingCache.enabled=true",
                    "-PagentBuildReuse.stagingCache.dir=$stagingDir",
                    "-PagentBuildReuse.journalDir=$journalDir",
                    "-PagentBuildReuse.sessionId=$sessionId"
                )
                .build()
        } finally {
            journalStore.clearActiveInvocation(sessionId)
        }
    }

    private fun createTwoModuleJavaProject(
        dir: Path,
        withPlugin: Boolean,
        modAVersion: String,
        modBVersion: String,
        httpCacheUrl: String? = null
    ) {
        Files.createDirectories(dir.resolve("modA"))
        Files.createDirectories(dir.resolve("modB"))
        val settings = buildString {
            if (withPlugin) appendLine("plugins { id(\"io.github.cdsap.agent-build-reuse\") }")
            appendLine("rootProject.name = \"two-mod\"")
            appendLine("include(\":modA\", \":modB\")")
            if (httpCacheUrl != null) {
                appendLine(
                    """
                    buildCache {
                        local { isEnabled = false }
                        remote<HttpBuildCache> {
                            url = uri("$httpCacheUrl")
                            isPush = false
                            isAllowInsecureProtocol = true
                        }
                    }
                    """.trimIndent()
                )
            }
        }
        Files.writeString(dir.resolve("settings.gradle.kts"), settings)
        Files.writeString(dir.resolve("build.gradle.kts"), "")
        Files.writeString(dir.resolve("modA/build.gradle.kts"), "plugins { `java-library` }\n")
        Files.writeString(dir.resolve("modB/build.gradle.kts"), "plugins { `java-library` }\ndependencies { implementation(project(\":modA\")) }\n")

        val srcA = dir.resolve("modA/src/main/java/com/example/ModA.java")
        Files.createDirectories(srcA.parent)
        Files.writeString(srcA, "package com.example; public class ModA { public static String v() { return \"$modAVersion\"; } }\n")
        writeModB(dir, modBVersion)
    }

    private fun writeModB(dir: Path, version: String) {
        val srcB = dir.resolve("modB/src/main/java/com/example/ModB.java")
        Files.createDirectories(srcB.parent)
        Files.writeString(srcB, "package com.example; public class ModB { public static String v() { return ModA.v() + \":$version\"; } }\n")
    }
}
