package io.github.cdsap.agentbuildreuse.core

import com.sun.net.httpserver.HttpServer
import io.github.cdsap.agentbuildreuse.core.cache.StagingCacheStore
import io.github.cdsap.agentbuildreuse.core.checkpoint.CandidateRejectionReason
import io.github.cdsap.agentbuildreuse.core.checkpoint.CheckpointSelector
import io.github.cdsap.agentbuildreuse.core.checkpoint.HttpCachePromoter
import io.github.cdsap.agentbuildreuse.core.checkpoint.PromotionMode
import io.github.cdsap.agentbuildreuse.core.digest.Digests
import io.github.cdsap.agentbuildreuse.core.journal.CacheServiceEvent
import io.github.cdsap.agentbuildreuse.core.journal.InvocationRecord
import io.github.cdsap.agentbuildreuse.core.model.BuildInvocation
import io.github.cdsap.agentbuildreuse.core.model.CacheOrigin
import io.github.cdsap.agentbuildreuse.core.model.InvocationOutcome
import io.github.cdsap.agentbuildreuse.core.model.SourceState
import io.github.cdsap.agentbuildreuse.core.model.ToolchainInfo
import io.github.cdsap.agentbuildreuse.core.storage.LocalFileStore
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertFalse
import org.junit.jupiter.api.Assertions.assertNotNull
import org.junit.jupiter.api.Assertions.assertNull
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test
import org.junit.jupiter.api.io.TempDir
import java.net.InetSocketAddress
import java.nio.file.Path
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.atomic.AtomicBoolean

class CheckpointSelectorAndPromoterTest {

    private val selector = CheckpointSelector()

    @Test
    fun `combines multiple valid invocations at same source and applies conservative failure invalidation`() {
        val treeA = "a".repeat(40)
        val treeB = "b".repeat(40)
        val extDigest = Digests.sha256("ext")
        val stateA = SourceState(gitTreeSha = treeA, headCommitSha = treeA, externalInputsDigest = extDigest)
        val stateB = SourceState(gitTreeSha = treeB, headCommitSha = treeA, externalInputsDigest = extDigest)

        val inv1Stale = invocation(1, stateA, listOf(":app:assemble"), InvocationOutcome.SUCCEEDED, true)
        val inv2Pass = invocation(2, stateB, listOf(":app:assemble"), InvocationOutcome.SUCCEEDED, true)
        val inv3Fail = invocation(3, stateB, listOf(":app:test"), InvocationOutcome.FAILED, false)
        val inv4PassAssemble = invocation(4, stateB, listOf(":app:assemble"), InvocationOutcome.SUCCEEDED, true)
        val inv5PassTest = invocation(5, stateB, listOf(":app:test"), InvocationOutcome.SUCCEEDED, true)

        // Stale tree rejected
        val stale = selector.selectCandidate(listOf(inv1Stale), stateB, setOf(":app:assemble"))
        assertFalse(stale.eligible)
        assertEquals(CandidateRejectionReason.STALE_SOURCE, stale.rejectionReason)

        // Failure at seq 3 invalidates seq 2
        val invalidated = selector.selectCandidate(listOf(inv2Pass, inv3Fail), stateB, setOf(":app:assemble"))
        assertFalse(invalidated.eligible)
        assertEquals(CandidateRejectionReason.INVALIDATED_BY_LATER_FAILURE, invalidated.rejectionReason)

        // Seq 4 alone misses :app:test
        val missingTask = selector.selectCandidate(listOf(inv2Pass, inv3Fail, inv4PassAssemble), stateB, setOf(":app:assemble", ":app:test"))
        assertFalse(missingTask.eligible)
        assertEquals(CandidateRejectionReason.MISSING_REQUIRED_TASKS, missingTask.rejectionReason)
        assertEquals(setOf(":app:test"), missingTask.missingTasks)

        // Seq 4 + Seq 5 after failure combine to cover both tasks
        val ok = selector.selectCandidate(listOf(inv1Stale, inv2Pass, inv3Fail, inv4PassAssemble, inv5PassTest), stateB, setOf(":app:assemble", ":app:test"))
        assertTrue(ok.eligible)
        assertEquals(listOf("inv-4", "inv-5"), ok.selectedInvocations.map { it.invocation.invocationId })
    }

    @Test
    fun `promotes selected entries idempotently, excludes obsolete and upstream-only entries, and rejects partial uploads`(@TempDir temp: Path) {
        val staging = StagingCacheStore(temp.resolve("staging"))
        val store = LocalFileStore(temp.resolve("store"))

        val keyIter1Kept = "keptiter1key00001"
        val keyIter1Obsolete = "obsoleteiter10002"
        val keyIter3Final = "finaliter3key0003"
        val keyUpstreamOnly = "upstreamonly00004"

        staging.stageFromWriter(keyIter1Kept, CacheOrigin.LOCAL_AGENT, "inv-1") { it.write("modA-iter1".toByteArray()) }
        staging.stageFromWriter(keyIter1Obsolete, CacheOrigin.LOCAL_AGENT, "inv-1") { it.write("modB-iter1-obsolete".toByteArray()) }
        staging.stageFromWriter(keyIter3Final, CacheOrigin.LOCAL_AGENT, "inv-3") { it.write("modB-iter3-final".toByteArray()) }
        staging.stageFromWriter(keyUpstreamOnly, CacheOrigin.UPSTREAM_REMOTE, "inv-3") { it.write("upstream-hit".toByteArray()) }

        val validationEvents = listOf(
            CacheServiceEvent(invocationId = "val-1", sessionId = "s-val", nativeKey = keyIter1Kept, operation = "LOAD", origin = CacheOrigin.STAGING_LOCAL, hit = true, sizeBytes = 10, timestamp = "2026-12-10T00:00:00Z"),
            CacheServiceEvent(invocationId = "val-1", sessionId = "s-val", nativeKey = keyIter3Final, operation = "LOAD", origin = CacheOrigin.STAGING_LOCAL, hit = true, sizeBytes = 16, timestamp = "2026-12-10T00:00:01Z"),
            CacheServiceEvent(invocationId = "val-1", sessionId = "s-val", nativeKey = keyUpstreamOnly, operation = "LOAD", origin = CacheOrigin.UPSTREAM_REMOTE, hit = true, sizeBytes = 12, timestamp = "2026-12-10T00:00:02Z")
        )

        val remoteEntries = ConcurrentHashMap<String, ByteArray>()
        val failSecondKey = AtomicBoolean(true)
        val server = HttpServer.create(InetSocketAddress("127.0.0.1", 0), 0)
        server.createContext("/cache/") { exchange ->
            val key = exchange.requestURI.path.removePrefix("/cache/")
            when (exchange.requestMethod) {
                "GET" -> {
                    val data = remoteEntries[key]
                    if (data == null) exchange.sendResponseHeaders(404, -1)
                    else {
                        exchange.sendResponseHeaders(200, data.size.toLong())
                        exchange.responseBody.use { it.write(data) }
                    }
                }
                "PUT" -> {
                    if (failSecondKey.get() && key == keyIter3Final) {
                        exchange.sendResponseHeaders(500, -1)
                    } else {
                        remoteEntries[key] = exchange.requestBody.readAllBytes()
                        exchange.sendResponseHeaders(201, -1)
                    }
                }
                else -> exchange.sendResponseHeaders(405, -1)
            }
            exchange.close()
        }
        server.start()

        try {
            val cacheUrl = "http://127.0.0.1:${server.address.port}/cache/"
            val promoter = HttpCachePromoter(staging, store, maxRetries = 0)
            val plan = promoter.planPromotion(PromotionMode.FINAL_VALIDATION, validationEvents)

            assertEquals(setOf(keyIter1Kept, keyIter3Final), plan.selectedEntries.map { it.nativeKey }.toSet())
            assertEquals(listOf(keyIter1Obsolete), plan.excludedObsoleteKeys)
            assertEquals(listOf(keyUpstreamOnly), plan.excludedUpstreamKeys)

            val sourceState = SourceState(
                gitTreeSha = "c".repeat(40),
                headCommitSha = "c".repeat(40),
                externalInputsDigest = Digests.sha256("none")
            )

            // Dry run uploads nothing and publishes no checkpoint
            val dry = promoter.promote(
                plan = plan,
                targetScopedCacheUrl = cacheUrl,
                repositoryId = "cdsap/demo",
                namespace = "default",
                sourceState = sourceState,
                selectedInvocationIds = listOf("inv-3"),
                requiredTasks = listOf(":app:assemble"),
                producerIdentity = "agent-1",
                dryRun = true
            )
            assertTrue(dry.success)
            assertTrue(dry.dryRun)
            assertNull(dry.checkpoint)
            assertTrue(remoteEntries.isEmpty())

            // Partial upload failure -> reports failure and MUST NOT publish checkpoint
            val partial = promoter.promote(
                plan = plan,
                targetScopedCacheUrl = cacheUrl,
                repositoryId = "cdsap/demo",
                namespace = "default",
                sourceState = sourceState,
                selectedInvocationIds = listOf("inv-3"),
                requiredTasks = listOf(":app:assemble"),
                producerIdentity = "agent-1"
            )
            assertFalse(partial.success)
            assertNull(partial.checkpoint)
            assertTrue(partial.failedKeys.containsKey(keyIter3Final))

            // Retry after transient failure heals -> skips already-uploaded key, uploads missing key, publishes checkpoint!
            failSecondKey.set(false)
            val ok1 = promoter.promote(
                plan = plan,
                targetScopedCacheUrl = cacheUrl,
                repositoryId = "cdsap/demo",
                namespace = "default",
                sourceState = sourceState,
                selectedInvocationIds = listOf("inv-3"),
                requiredTasks = listOf(":app:assemble"),
                producerIdentity = "agent-1"
            )
            assertTrue(ok1.success)
            assertNotNull(ok1.checkpoint)
            assertEquals(1, ok1.skippedAlreadyPresentCount)
            assertEquals(1, ok1.uploadedCount)
            assertEquals(setOf(keyIter1Kept, keyIter3Final), remoteEntries.keys)

            // Second retry is 100% idempotent (skips both already-present identical entries)
            val ok2 = promoter.promote(
                plan = plan,
                targetScopedCacheUrl = cacheUrl,
                repositoryId = "cdsap/demo",
                namespace = "default",
                sourceState = sourceState,
                selectedInvocationIds = listOf("inv-3"),
                requiredTasks = listOf(":app:assemble"),
                producerIdentity = "agent-1"
            )
            assertTrue(ok2.success)
            assertEquals(0, ok2.uploadedCount)
            assertEquals(2, ok2.skippedAlreadyPresentCount)
            assertEquals(ok1.checkpoint!!.checkpointId, ok2.checkpoint!!.checkpointId)
        } finally {
            server.stop(0)
        }
    }

    private fun invocation(
        seq: Long,
        source: SourceState,
        tasks: List<String>,
        outcome: InvocationOutcome,
        eligible: Boolean
    ): InvocationRecord = InvocationRecord(
        invocation = BuildInvocation(
            invocationId = "inv-$seq",
            sessionId = "sess-1",
            sequence = seq,
            sourceBefore = source,
            sourceAfter = source,
            requestedTasks = tasks,
            toolchain = ToolchainInfo("9.7.1", "17", "Temurin", "Linux", "amd64"),
            outcome = outcome,
            startedAt = "2026-12-10T00:00:0${seq}Z",
            finishedAt = "2026-12-10T00:00:0${seq}Z"
        ),
        completed = true,
        eligibleForCheckpoint = eligible,
        exitCode = if (outcome == InvocationOutcome.SUCCEEDED) 0 else 1
    )
}
