package io.github.cdsap.agentbuildreuse.gradle

import com.sun.net.httpserver.HttpServer
import io.github.cdsap.agentbuildreuse.core.cache.StagingCacheStore
import io.github.cdsap.agentbuildreuse.core.journal.FileInvocationJournalStore
import io.github.cdsap.agentbuildreuse.core.model.CacheOrigin
import org.gradle.caching.BuildCacheKey
import org.gradle.testkit.runner.GradleRunner
import org.gradle.testkit.runner.TaskOutcome
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertFalse
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test
import org.junit.jupiter.api.io.TempDir
import java.io.ByteArrayOutputStream
import java.net.InetSocketAddress
import java.net.URI
import java.net.http.HttpClient
import java.net.http.HttpRequest
import java.net.http.HttpResponse
import java.nio.file.Files
import java.nio.file.Path
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.atomic.AtomicInteger

class StagingBuildCacheIntegrationTest {

    @Test
    fun `stages native entries with zero upstream PUTs, serves FROM-CACHE locally, and restores on unmodified HTTP consumer`(@TempDir temp: Path) {
        val httpEntries = ConcurrentHashMap<String, ByteArray>()
        val putCount = AtomicInteger(0)
        val getHits = AtomicInteger(0)
        val getMisses = AtomicInteger(0)

        val server = startHttpCache(httpEntries, putCount, getHits, getMisses)
        val upstreamUrl = "http://127.0.0.1:${server.address.port}/cache/"

        try {
            val agentDir = temp.resolve("agent-ws")
            val stagingDir = temp.resolve("staging-cache")
            val journalDir = temp.resolve("journal")
            createCacheableProject(agentDir, withPlugin = true)

            // 1. Agent build 1: stages entries locally, ZERO upstream PUTs, CC stored
            val build1 = GradleRunner.create()
                .withProjectDir(agentDir.toFile())
                .withPluginClasspath()
                .withArguments(
                    ":compileJava",
                    "--build-cache",
                    "--configuration-cache",
                    "-PagentBuildReuse.stagingCache.enabled=true",
                    "-PagentBuildReuse.stagingCache.dir=$stagingDir",
                    "-PagentBuildReuse.stagingCache.upstreamUrl=$upstreamUrl",
                    "-PagentBuildReuse.journalDir=$journalDir",
                    "-PagentBuildReuse.sessionId=sess-cache"
                )
                .build()
            assertEquals(TaskOutcome.SUCCESS, build1.task(":compileJava")?.outcome)
            assertTrue(build1.output.contains("Configuration cache entry stored"))
            assertEquals(0, putCount.get(), "Agent iterations must never PUT to upstream cache")

            val stagingStore = StagingCacheStore(stagingDir)
            val stagedEntries = stagingStore.listEntries()
            assertTrue(stagedEntries.isNotEmpty(), "Expected native cache entries in staging")
            assertTrue(stagedEntries.all { it.origin == CacheOrigin.LOCAL_AGENT })

            // 2. Remove build outputs AND .gradle execution history -> Build 2 hits staging FROM-CACHE!
            agentDir.resolve("build").toFile().deleteRecursively()
            agentDir.resolve(".gradle").toFile().deleteRecursively()
            val build2 = GradleRunner.create()
                .withProjectDir(agentDir.toFile())
                .withPluginClasspath()
                .withArguments(
                    ":compileJava",
                    "--build-cache",
                    "--configuration-cache",
                    "-PagentBuildReuse.stagingCache.enabled=true",
                    "-PagentBuildReuse.stagingCache.dir=$stagingDir",
                    "-PagentBuildReuse.stagingCache.upstreamUrl=$upstreamUrl",
                    "-PagentBuildReuse.journalDir=$journalDir",
                    "-PagentBuildReuse.sessionId=sess-cache"
                )
                .build()
            assertEquals(TaskOutcome.FROM_CACHE, build2.task(":compileJava")?.outcome)
            assertEquals(0, putCount.get(), "Still zero upstream PUTs")

            // Build 3 (without wiping .gradle): Configuration Cache is reused cleanly
            val build3 = GradleRunner.create()
                .withProjectDir(agentDir.toFile())
                .withPluginClasspath()
                .withArguments(
                    ":compileJava",
                    "--build-cache",
                    "--configuration-cache",
                    "-PagentBuildReuse.stagingCache.enabled=true",
                    "-PagentBuildReuse.stagingCache.dir=$stagingDir",
                    "-PagentBuildReuse.stagingCache.upstreamUrl=$upstreamUrl",
                    "-PagentBuildReuse.journalDir=$journalDir",
                    "-PagentBuildReuse.sessionId=sess-cache"
                )
                .build()
            assertTrue(build3.output.contains("Reusing configuration cache"))

            // 3. Upload opaque staged bytes UNCHANGED to standard HTTP cache server
            val client = HttpClient.newHttpClient()
            stagedEntries.forEach { entry ->
                val bytes = stagingStore.readVerified(entry.nativeKey)!!.second
                val req = HttpRequest.newBuilder(URI.create("$upstreamUrl${entry.nativeKey}"))
                    .PUT(HttpRequest.BodyPublishers.ofByteArray(bytes))
                    .build()
                val resp = client.send(req, HttpResponse.BodyHandlers.discarding())
                assertEquals(201, resp.statusCode())
            }

            // 4. Unmodified standard Gradle consumer (no plugin!) gets native FROM-CACHE hits!
            val consumerDir = temp.resolve("ci-consumer")
            createCacheableProject(consumerDir, withPlugin = false, httpCacheUrl = upstreamUrl)
            val ciBuild = GradleRunner.create()
                .withProjectDir(consumerDir.toFile())
                .withArguments(":compileJava", "--build-cache")
                .build()
            assertEquals(TaskOutcome.FROM_CACHE, ciBuild.task(":compileJava")?.outcome)
            assertTrue(Files.isRegularFile(consumerDir.resolve("build/classes/java/main/com/example/Hello.class")))
            assertTrue(getHits.get() >= 1)

            // 5. Verify upstream GET hit works via StagingBuildCacheService with empty staging & zero PUTs
            val putCountBeforeUpstreamRead = putCount.get()
            val secondAgentDir = temp.resolve("agent-ws-2")
            val emptyStagingDir = temp.resolve("staging-empty")
            createCacheableProject(secondAgentDir, withPlugin = true)
            val buildUpstreamHit = GradleRunner.create()
                .withProjectDir(secondAgentDir.toFile())
                .withPluginClasspath()
                .withArguments(
                    ":compileJava",
                    "--build-cache",
                    "-PagentBuildReuse.stagingCache.enabled=true",
                    "-PagentBuildReuse.stagingCache.dir=$emptyStagingDir",
                    "-PagentBuildReuse.stagingCache.upstreamUrl=$upstreamUrl",
                    "-PagentBuildReuse.journalDir=$journalDir",
                    "-PagentBuildReuse.sessionId=sess-upstream"
                )
                .build()
            assertEquals(
                TaskOutcome.FROM_CACHE,
                buildUpstreamHit.task(":compileJava")?.outcome,
                "Expected FROM_CACHE from upstream. httpKeys=${httpEntries.keys} getHits=${getHits.get()} getMisses=${getMisses.get()} Output:\n${buildUpstreamHit.output}\nEvents: ${FileInvocationJournalStore(journalDir).readCacheEvents("sess-upstream")}"
            )
            assertEquals(putCountBeforeUpstreamRead, putCount.get(), "Upstream GET hit must never write-through PUT")

            val journalStore = FileInvocationJournalStore(journalDir)
            val upstreamEvents = journalStore.readCacheEvents("sess-upstream")
            assertTrue(upstreamEvents.any { it.operation == "LOAD" && it.origin == CacheOrigin.UPSTREAM_REMOTE && it.hit })
        } finally {
            server.stop(0)
        }
    }

    @Test
    fun `rejects corrupted staged entry and truncated upstream downloads safely`(@TempDir temp: Path) {
        val stagingStore = StagingCacheStore(temp.resolve("staging"))
        // Seed and corrupt a staged payload
        val keyStr = "corruptkey0123456789"
        stagingStore.stageFromWriter(keyStr, CacheOrigin.LOCAL_AGENT, "inv-1") { it.write("valid-bytes".toByteArray()) }
        Files.writeString(stagingStore.payloadPath(keyStr), "tampered!")

        // Start a flaky server that advertises Content-Length: 500 but closes after 5 bytes
        val flakyServer = HttpServer.create(InetSocketAddress("127.0.0.1", 0), 0)
        flakyServer.createContext("/cache/") { exchange ->
            exchange.responseHeaders.add("Content-Length", "500")
            exchange.sendResponseHeaders(200, 500)
            exchange.responseBody.write("short".toByteArray())
            exchange.responseBody.close()
        }
        flakyServer.start()

        try {
            val service = StagingBuildCacheService(
                stagingStore = stagingStore,
                journalStore = null,
                sessionId = "s",
                upstreamUrl = "http://127.0.0.1:${flakyServer.address.port}/cache/",
                upstreamAuthHeader = null,
                retainUpstreamLocally = false,
                maxRetries = 1
            )
            val fakeKey = object : BuildCacheKey {
                override fun getHashCode(): String = keyStr
                override fun toByteArray(): ByteArray = keyStr.toByteArray()
            }
            val out = ByteArrayOutputStream()
            val loaded = service.load(fakeKey) { input -> input.copyTo(out) }
            assertFalse(loaded, "Corrupted staging + truncated upstream download must return cache miss")
            assertEquals(0, out.size(), "Reader must never receive corrupted or partial bytes")
        } finally {
            flakyServer.stop(0)
        }
    }

    @Test
    fun `propagates upstreamAuthHeader from Gradle property to authenticated HTTP cache`(@TempDir temp: Path) {
        val entries = ConcurrentHashMap<String, ByteArray>()
        val expectedAuth = "Bearer upstream-secret-token"
        val authHits = AtomicInteger(0)
        val authRejects = AtomicInteger(0)

        val server = HttpServer.create(InetSocketAddress("127.0.0.1", 0), 0)
        server.createContext("/cache/") { exchange ->
            val key = exchange.requestURI.path.removePrefix("/cache/")
            val auth = exchange.requestHeaders.getFirst("Authorization")
            when (exchange.requestMethod) {
                "PUT" -> {
                    entries[key] = exchange.requestBody.readAllBytes()
                    exchange.sendResponseHeaders(201, -1)
                }
                "GET" -> {
                    if (auth != expectedAuth) {
                        authRejects.incrementAndGet()
                        exchange.sendResponseHeaders(401, -1)
                    } else {
                        val data = entries[key]
                        if (data == null) {
                            exchange.sendResponseHeaders(404, -1)
                        } else {
                            authHits.incrementAndGet()
                            exchange.sendResponseHeaders(200, data.size.toLong())
                            exchange.responseBody.use { it.write(data) }
                        }
                    }
                }
                else -> exchange.sendResponseHeaders(405, -1)
            }
            exchange.close()
        }
        server.start()
        val upstreamUrl = "http://127.0.0.1:${server.address.port}/cache/"

        try {
            // Seed cache entry via a first build and upload staged entry
            val producerDir = temp.resolve("producer")
            val producerStaging = temp.resolve("producer-staging")
            createCacheableProject(producerDir, withPlugin = true)
            GradleRunner.create()
                .withProjectDir(producerDir.toFile())
                .withPluginClasspath()
                .withArguments(
                    ":compileJava",
                    "--build-cache",
                    "-PagentBuildReuse.stagingCache.enabled=true",
                    "-PagentBuildReuse.stagingCache.dir=$producerStaging"
                )
                .build()

            val stagingStore = StagingCacheStore(producerStaging)
            val client = HttpClient.newHttpClient()
            stagingStore.listEntries().forEach { entry ->
                val bytes = stagingStore.readVerified(entry.nativeKey)!!.second
                val req = HttpRequest.newBuilder(URI.create("$upstreamUrl${entry.nativeKey}"))
                    .PUT(HttpRequest.BodyPublishers.ofByteArray(bytes))
                    .build()
                assertEquals(201, client.send(req, HttpResponse.BodyHandlers.discarding()).statusCode())
            }

            // Consumer with upstreamToken gets authenticated FROM-CACHE hit
            val consumerDir = temp.resolve("consumer-auth")
            val consumerStaging = temp.resolve("consumer-staging")
            createCacheableProject(consumerDir, withPlugin = true)
            val authedBuild = GradleRunner.create()
                .withProjectDir(consumerDir.toFile())
                .withPluginClasspath()
                .withArguments(
                    ":compileJava",
                    "--build-cache",
                    "-PagentBuildReuse.stagingCache.enabled=true",
                    "-PagentBuildReuse.stagingCache.dir=$consumerStaging",
                    "-PagentBuildReuse.stagingCache.upstreamUrl=$upstreamUrl",
                    "-PagentBuildReuse.stagingCache.upstreamToken=upstream-secret-token"
                )
                .build()
            assertEquals(TaskOutcome.FROM_CACHE, authedBuild.task(":compileJava")?.outcome)
            assertTrue(authHits.get() >= 1, "Expected at least one authenticated upstream GET hit")
            assertEquals(0, authRejects.get(), "Expected zero 401 rejections when token is configured")
        } finally {
            server.stop(0)
        }
    }

    private fun startHttpCache(
        entries: ConcurrentHashMap<String, ByteArray>,
        putCount: AtomicInteger,
        getHits: AtomicInteger,
        getMisses: AtomicInteger
    ): HttpServer {
        val server = HttpServer.create(InetSocketAddress("127.0.0.1", 0), 0)
        server.createContext("/cache/") { exchange ->
            val key = exchange.requestURI.path.removePrefix("/cache/")
            when (exchange.requestMethod) {
                "GET" -> {
                    val data = entries[key]
                    if (data == null) {
                        getMisses.incrementAndGet()
                        exchange.sendResponseHeaders(404, -1)
                    } else {
                        getHits.incrementAndGet()
                        exchange.sendResponseHeaders(200, data.size.toLong())
                        exchange.responseBody.use { it.write(data) }
                    }
                }
                "PUT" -> {
                    val body = exchange.requestBody.readAllBytes()
                    entries[key] = body
                    putCount.incrementAndGet()
                    exchange.sendResponseHeaders(201, -1)
                }
                else -> exchange.sendResponseHeaders(405, -1)
            }
            exchange.close()
        }
        server.start()
        return server
    }

    private fun createCacheableProject(
        projectDir: Path,
        withPlugin: Boolean,
        httpCacheUrl: String? = null
    ) {
        Files.createDirectories(projectDir)
        val settings = buildString {
            if (withPlugin) {
                appendLine("plugins { id(\"io.github.cdsap.agent-build-reuse\") }")
            }
            appendLine("rootProject.name = \"cache-sample\"")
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
        Files.writeString(projectDir.resolve("settings.gradle.kts"), settings)
        Files.writeString(
            projectDir.resolve("build.gradle.kts"),
            """
            plugins {
                java
            }
            """.trimIndent()
        )
        val javaSrc = projectDir.resolve("src/main/java/com/example/Hello.java")
        Files.createDirectories(javaSrc.parent)
        Files.writeString(
            javaSrc,
            """
            package com.example;
            public class Hello {
                public static String greeting() { return "deterministic-output-v1"; }
            }
            """.trimIndent()
        )
    }
}
