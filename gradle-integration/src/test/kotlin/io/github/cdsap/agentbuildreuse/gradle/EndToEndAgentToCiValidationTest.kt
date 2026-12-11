package io.github.cdsap.agentbuildreuse.gradle

import com.sun.net.httpserver.HttpServer
import io.github.cdsap.agentbuildreuse.cli.CheckpointCoordinator
import io.github.cdsap.agentbuildreuse.cli.CiRestoreCoordinator
import io.github.cdsap.agentbuildreuse.core.cache.StagingCacheStore
import io.github.cdsap.agentbuildreuse.core.checkpoint.HttpCachePromoter
import io.github.cdsap.agentbuildreuse.core.checkpoint.PromotionMode
import io.github.cdsap.agentbuildreuse.core.digest.Digests
import io.github.cdsap.agentbuildreuse.core.identity.WorkingTreeIdentityImpl
import io.github.cdsap.agentbuildreuse.core.journal.ActiveInvocationPointer
import io.github.cdsap.agentbuildreuse.core.journal.FileInvocationJournalStore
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
import org.gradle.testkit.runner.GradleRunner
import org.gradle.testkit.runner.TaskOutcome
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertFalse
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test
import org.junit.jupiter.api.io.TempDir
import java.io.File
import java.net.InetSocketAddress
import java.nio.file.Files
import java.nio.file.Path
import java.time.Instant
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.atomic.AtomicInteger

/**
 * ABR-12 end-to-end validation of the complete agent-to-CI workflow across independent workspaces,
 * scoped native HTTP build cache, signed remote checkpoint server, post-edit incremental build,
 * and adversarial/fallback failure modes.
 */
class EndToEndAgentToCiValidationTest {

    @Test
    fun `complete agent iterations, failure recovery, promotion, commit binding, and fresh CI restore succeed with clean parity`(@TempDir temp: Path) {
        val repoId = "cdsap/e2e-demo"
        val signingSecret = "e2e-signing-secret"
        val prodToken = ScopedToken("prod-tok", "agent-producer", repoId, "default", setOf(TokenRole.PRODUCER_WRITE, TokenRole.PROMOTER_BIND))
        val ciToken = ScopedToken("ci-tok", "ci-consumer", repoId, "default", setOf(TokenRole.CI_READ))

        val httpCacheEntries = ConcurrentHashMap<String, ByteArray>()
        val cachePuts = AtomicInteger(0)
        val cacheServer = startHttpCache(httpCacheEntries, cachePuts)
        val checkpointServer = ScopedHttpCheckpointServer(
            storageDir = temp.resolve("remote-checkpoint-store"),
            tokens = listOf(prodToken, ciToken),
            signingSecret = signingSecret
        )

        try {
            val remoteCacheUrl = "http://127.0.0.1:${cacheServer.address.port}/cache/"
            val agentRepo = temp.resolve("agent-workspace")
            val stagingDir = temp.resolve("agent-staging")
            val journalDir = temp.resolve("agent-journal")

            // 1. Initialize agent Git repo
            writeFixtureProject(agentRepo, withPlugin = true, coreVer = "core-v1", appVer = "app-iter1")
            initGitRepo(agentRepo.toFile())

            // Agent iteration 1: valid build -> staged locally, ZERO remote cache PUTs
            runStagedGradle(agentRepo, stagingDir, journalDir, "e2e-sess", "iter-1")
            assertEquals(0, cachePuts.get(), "No remote cache PUTs during iteration 1")

            // Agent iteration 2: intentional compile failure -> fails cleanly, ZERO remote cache PUTs
            writeAppSource(agentRepo, broken = true, version = "broken")
            val failed = GradleRunner.create()
                .withProjectDir(agentRepo.toFile())
                .withPluginClasspath()
                .withArguments(
                    ":core:compileJava", ":app:compileJava", ":app:jar",
                    "--build-cache",
                    "-PagentBuildReuse.stagingCache.enabled=true",
                    "-PagentBuildReuse.stagingCache.dir=$stagingDir",
                    "-PagentBuildReuse.journalDir=$journalDir",
                    "-PagentBuildReuse.sessionId=e2e-sess"
                )
                .buildAndFail()
            assertEquals(TaskOutcome.FAILED, failed.task(":app:compileJava")?.outcome)
            assertEquals(0, cachePuts.get(), "No remote cache PUTs during failed iteration 2")

            // Agent iteration 3: final valid source -> builds, commits, still ZERO remote PUTs before promotion
            writeAppSource(agentRepo, broken = false, version = "app-final")
            runStagedGradle(agentRepo, stagingDir, journalDir, "e2e-sess", "iter-3")
            assertEquals(0, cachePuts.get(), "No remote cache PUTs prior to promotion")

            runGit(agentRepo.toFile(), "add", "-A")
            runGit(agentRepo.toFile(), "commit", "-m", "final validated feature")
            val finalCommit = runGit(agentRepo.toFile(), "rev-parse", "HEAD").trim()
            val finalSource = WorkingTreeIdentityImpl(agentRepo.toFile()).computeSourceState()

            // Compute clean reference JAR digest for exact correctness verification
            val cleanRefDir = temp.resolve("clean-reference")
            runGit(temp.toFile(), "clone", agentRepo.toAbsolutePath().toString(), cleanRefDir.toAbsolutePath().toString())
            writeFixtureSettings(cleanRefDir, withPlugin = false, httpCacheUrl = null)
            GradleRunner.create().withProjectDir(cleanRefDir.toFile()).withArguments(":app:jar").build()
            val cleanJarDigestV1 = Digests.sha256File(cleanRefDir.resolve("app/build/libs/app.jar"))

            // 2. Final validation + selective native cache promotion + OUTPUTS_ONLY project-state publish
            val valDir = temp.resolve("fresh-validation")
            runGit(temp.toFile(), "clone", agentRepo.toAbsolutePath().toString(), valDir.toAbsolutePath().toString())
            val valRes = runStagedGradle(valDir, stagingDir, journalDir, "e2e-sess-val", "val-1")
            assertEquals(TaskOutcome.FROM_CACHE, valRes.task(":core:compileJava")?.outcome)
            assertEquals(TaskOutcome.FROM_CACHE, valRes.task(":app:compileJava")?.outcome)

            val remoteProd = HttpRemoteCheckpointStore(checkpointServer.baseUrl, repoId, "default", prodToken.token, signingSecret)
            val valEvents = FileInvocationJournalStore(journalDir).readCacheEvents("e2e-sess-val", "val-1")
            val promoter = HttpCachePromoter(StagingCacheStore(stagingDir), remoteProd)
            val plan = promoter.planPromotion(PromotionMode.FINAL_VALIDATION, valEvents)
            assertTrue(plan.excludedObsoleteKeys.isNotEmpty(), "Obsolete iteration-1 entry must be excluded from promotion")

            val promoReport = promoter.promote(
                plan = plan,
                targetScopedCacheUrl = remoteCacheUrl,
                repositoryId = repoId,
                namespace = "default",
                sourceState = finalSource,
                selectedInvocationIds = listOf("iter-3"),
                requiredTasks = listOf(":core:compileJava", ":app:compileJava", ":app:jar"),
                producerIdentity = "agent-producer"
            )
            assertTrue(promoReport.success)
            assertTrue(cachePuts.get() > 0)

            val compat = CompatibilityRequirements(
                gradleVersion = "9.7.1",
                javaMajorVersion = System.getProperty("java.version", "17").substringBefore('.'),
                javaVendor = System.getProperty("java.vendor", "unknown"),
                osFamily = System.getProperty("os.name", "unknown").substringBefore(' ').lowercase(),
                osArch = System.getProperty("os.arch", "unknown")
            )
            val stateArtifacts = ArchiveProjectStateAdapter(remoteProd).capture(
                CaptureRequest(agentRepo, ProjectStateProfile.OUTPUTS_ONLY, compat, listOf("app/build/libs"))
            )
            val fullCheckpoint = Checkpoint(
                checkpointId = "${promoReport.checkpoint!!.checkpointId}-full",
                repositoryId = repoId,
                namespace = "default",
                sourceState = finalSource,
                selectedInvocationIds = listOf("iter-3"),
                requestedTaskCoverage = listOf(":core:compileJava", ":app:compileJava", ":app:jar"),
                cacheEntries = promoReport.checkpoint!!.cacheEntries,
                stateArtifacts = stateArtifacts,
                trustPolicy = TrustPolicy(producerIdentity = "agent-producer"),
                createdAt = Instant.now().toString()
            )
            val cpDigest = remoteProd.publishCheckpoint(fullCheckpoint)
            remoteProd.bindCommit(
                CommitBinding(
                    repositoryId = repoId,
                    namespace = "default",
                    commitSha = finalCommit,
                    treeSha = finalSource.gitTreeSha!!,
                    checkpointId = fullCheckpoint.checkpointId,
                    checkpointDigest = cpDigest,
                    revision = 1,
                    publishedAt = Instant.now().toString()
                )
            )

            // 3. Independent fresh CI checkout (different path, read-only CI token!)
            val ciCheckout = temp.resolve("fresh-ci-runner-checkout")
            runGit(temp.toFile(), "clone", agentRepo.toAbsolutePath().toString(), ciCheckout.toAbsolutePath().toString())
            val ciRestore = CiRestoreCoordinator.forRemote(
                ciCheckout.toFile(), checkpointServer.baseUrl, repoId, "default", ciToken.token, signingSecret
            ).restoreForCheckedOutCommit(
                repositoryId = repoId,
                commitRef = finalCommit,
                profile = ProjectStateProfile.OUTPUTS_ONLY,
                compatibility = compat
            )
            assertTrue(ciRestore.restored)
            assertEquals(1, ciRestore.restoredArtifactsCount)

            // Run normal unmodified Gradle build with scoped HTTP build cache -> FROM-CACHE hits + exact clean output parity!
            writeFixtureSettings(ciCheckout, withPlugin = false, httpCacheUrl = remoteCacheUrl)
            val ciBuild = GradleRunner.create()
                .withProjectDir(ciCheckout.toFile())
                .withArguments(":core:compileJava", ":app:compileJava", ":app:jar", "--build-cache")
                .build()
            assertEquals(TaskOutcome.FROM_CACHE, ciBuild.task(":core:compileJava")?.outcome)
            assertEquals(TaskOutcome.FROM_CACHE, ciBuild.task(":app:compileJava")?.outcome)
            assertEquals(cleanJarDigestV1, Digests.sha256File(ciCheckout.resolve("app/build/libs/app.jar")))

            // 4. Subsequent source edit in CI rebuilds cleanly and matches clean v2 reference!
            writeAppSource(ciCheckout, broken = false, version = "app-post-edit")
            GradleRunner.create().withProjectDir(ciCheckout.toFile()).withArguments(":app:jar", "--build-cache").build()
            val ciEditedDigest = Digests.sha256File(ciCheckout.resolve("app/build/libs/app.jar"))

            writeAppSource(cleanRefDir, broken = false, version = "app-post-edit")
            GradleRunner.create().withProjectDir(cleanRefDir.toFile()).withArguments(":app:jar").build()
            assertEquals(Digests.sha256File(cleanRefDir.resolve("app/build/libs/app.jar")), ciEditedDigest)

            // 5. Negative check: untrusted signing secret / changed toolchain fails safely to normal build
            val untrustedCheckout = temp.resolve("untrusted-ci-checkout")
            runGit(temp.toFile(), "clone", agentRepo.toAbsolutePath().toString(), untrustedCheckout.toAbsolutePath().toString())
            val untrustedRes = CiRestoreCoordinator.forRemote(
                untrustedCheckout.toFile(), checkpointServer.baseUrl, repoId, "default", ciToken.token, "wrong-secret"
            ).restoreForCheckedOutCommit(
                repositoryId = repoId,
                commitRef = finalCommit,
                profile = ProjectStateProfile.OUTPUTS_ONLY,
                compatibility = compat
            )
            assertFalse(untrustedRes.restored)
            assertTrue(untrustedRes.fallbackToNormalBuild)
            assertTrue(untrustedRes.reason.startsWith("UNTRUSTED_MANIFEST"))
        } finally {
            cacheServer.stop(0)
            checkpointServer.close()
        }
    }

    private fun runStagedGradle(
        projectDir: Path,
        stagingDir: Path,
        journalDir: Path,
        sessionId: String,
        invocationId: String
    ) = run {
        val journal = FileInvocationJournalStore(journalDir)
        journal.writeActiveInvocation(
            ActiveInvocationPointer(sessionId = sessionId, invocationId = invocationId, createdAt = Instant.now().toString())
        )
        try {
            GradleRunner.create()
                .withProjectDir(projectDir.toFile())
                .withPluginClasspath()
                .withArguments(
                    ":core:compileJava", ":app:compileJava", ":app:jar",
                    "--build-cache",
                    "-PagentBuildReuse.stagingCache.enabled=true",
                    "-PagentBuildReuse.stagingCache.dir=$stagingDir",
                    "-PagentBuildReuse.journalDir=$journalDir",
                    "-PagentBuildReuse.sessionId=$sessionId"
                )
                .build()
        } finally {
            journal.clearActiveInvocation(sessionId)
        }
    }

    private fun startHttpCache(entries: ConcurrentHashMap<String, ByteArray>, puts: AtomicInteger): HttpServer {
        val server = HttpServer.create(InetSocketAddress("127.0.0.1", 0), 0)
        server.createContext("/cache/") { exchange ->
            val key = exchange.requestURI.path.removePrefix("/cache/")
            when (exchange.requestMethod) {
                "GET" -> {
                    val data = entries[key]
                    if (data == null) exchange.sendResponseHeaders(404, -1)
                    else {
                        exchange.sendResponseHeaders(200, data.size.toLong())
                        exchange.responseBody.use { it.write(data) }
                    }
                }
                "PUT" -> {
                    entries[key] = exchange.requestBody.readAllBytes()
                    puts.incrementAndGet()
                    exchange.sendResponseHeaders(201, -1)
                }
                else -> exchange.sendResponseHeaders(405, -1)
            }
            exchange.close()
        }
        server.start()
        return server
    }

    private fun writeFixtureProject(dir: Path, withPlugin: Boolean, coreVer: String, appVer: String) {
        Files.createDirectories(dir.resolve("core/src/main/java/com/example/core"))
        Files.createDirectories(dir.resolve("app/src/main/java/com/example/app"))
        writeFixtureSettings(dir, withPlugin, null)
        Files.writeString(
            dir.resolve("build.gradle.kts"),
            """
            subprojects {
                tasks.withType<org.gradle.api.tasks.bundling.AbstractArchiveTask>().configureEach {
                    isPreserveFileTimestamps = false
                    isReproducibleFileOrder = true
                }
            }
            """.trimIndent()
        )
        Files.writeString(dir.resolve("core/build.gradle.kts"), "plugins { `java-library` }\n")
        Files.writeString(dir.resolve("app/build.gradle.kts"), "plugins { `java-library` }\ndependencies { implementation(project(\":core\")) }\n")
        Files.writeString(
            dir.resolve("core/src/main/java/com/example/core/CoreLib.java"),
            "package com.example.core; public class CoreLib { public static String ver() { return \"$coreVer\"; } }\n"
        )
        writeAppSource(dir, broken = false, version = appVer)
    }

    private fun writeFixtureSettings(dir: Path, withPlugin: Boolean, httpCacheUrl: String?) {
        val text = buildString {
            if (withPlugin) appendLine("plugins { id(\"io.github.cdsap.agent-build-reuse\") }")
            appendLine("rootProject.name = \"e2e-fixture\"")
            appendLine("include(\":core\", \":app\")")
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
        Files.writeString(dir.resolve("settings.gradle.kts"), text)
    }

    private fun writeAppSource(dir: Path, broken: Boolean, version: String) {
        val f = dir.resolve("app/src/main/java/com/example/app/App.java")
        Files.createDirectories(f.parent)
        val content = if (broken) {
            "package com.example.app; public class App { broken syntax }\n"
        } else {
            "package com.example.app; import com.example.core.CoreLib; public class App { public static String run() { return CoreLib.ver() + \":$version\"; } }\n"
        }
        Files.writeString(f, content)
    }

    private fun initGitRepo(repo: File) {
        runGit(repo, "init")
        runGit(repo, "config", "user.email", "agent@example.com")
        runGit(repo, "config", "user.name", "Agent")
        File(repo, ".gitignore").writeText(".gradle/\nbuild/\n.agent-build-reuse/\n")
        runGit(repo, "add", "-A")
        runGit(repo, "commit", "-m", "initial")
    }

    private fun runGit(dir: File, vararg args: String): String {
        val p = ProcessBuilder(listOf("git") + args).directory(dir).redirectErrorStream(true).start()
        val out = p.inputStream.bufferedReader().readText()
        assertEquals(0, p.waitFor(), "git ${args.joinToString(" ")} failed: $out")
        return out
    }
}
