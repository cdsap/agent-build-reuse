package io.github.cdsap.agentbuildreuse.projectstate

import io.github.cdsap.agentbuildreuse.core.checkpoint.OptimizedSelectionStatus
import io.github.cdsap.agentbuildreuse.core.checkpoint.TaskKeyObservation
import io.github.cdsap.agentbuildreuse.core.checkpoint.VersionGatedKeyAttributionSelector
import io.github.cdsap.agentbuildreuse.core.model.CacheOrigin
import io.github.cdsap.agentbuildreuse.core.storage.LocalFileStore
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test
import org.junit.jupiter.api.io.TempDir
import java.nio.file.Files
import java.nio.file.Path

class SelectiveTransferAndCasSpikeTest {

    @Test
    fun `version-gated key attribution matches fresh-validation keys when complete and falls back conservatively when incomplete`() {
        val selector = VersionGatedKeyAttributionSelector(supportedGradleVersions = setOf("9.7.1"))
        val observations = listOf(
            TaskKeyObservation(taskPath = ":core:compileJava", nativeKey = "key-core-iter1", origin = CacheOrigin.LOCAL_AGENT, invocationSequence = 1L, sourceTreeSha = "t1", provenance = "build-op"),
            TaskKeyObservation(taskPath = ":app:compileJava", nativeKey = "key-app-iter1", origin = CacheOrigin.LOCAL_AGENT, invocationSequence = 1L, sourceTreeSha = "t1", provenance = "build-op"),
            TaskKeyObservation(taskPath = ":app:compileJava", nativeKey = "key-app-iter3", origin = CacheOrigin.LOCAL_AGENT, invocationSequence = 3L, sourceTreeSha = "t3", provenance = "build-op")
        )

        // Complete coverage on supported Gradle 9.7.1 -> preserves earlier iter1 :core key + latest iter3 :app key!
        val complete = selector.selectKeysOrFallback("9.7.1", setOf(":core:compileJava", ":app:compileJava"), observations)
        assertEquals(OptimizedSelectionStatus.COMPLETE_KEY_COVERAGE, complete.status)
        assertEquals(setOf("key-core-iter1", "key-app-iter3"), complete.selectedKeys)

        // Missing attribution for :app:test -> conservative fallback to ABR-06 fresh validation
        val incomplete = selector.selectKeysOrFallback("9.7.1", setOf(":core:compileJava", ":app:test"), observations)
        assertEquals(OptimizedSelectionStatus.FALLBACK_TO_FRESH_VALIDATION, incomplete.status)
        assertEquals(setOf(":app:test"), incomplete.unattributedTasks)

        // Unsupported Gradle version -> conservative fallback
        val unsupported = selector.selectKeysOrFallback("8.10.0", setOf(":core:compileJava"), observations)
        assertEquals(OptimizedSelectionStatus.FALLBACK_TO_FRESH_VALIDATION, unsupported.status)

        // Included builds / transforms without telemetry -> conservative fallback
        val transformGap = selector.selectKeysOrFallback(
            "9.7.1",
            setOf(":core:compileJava"),
            observations,
            hasIncludedBuildsOrTransformsWithoutTelemetry = true
        )
        assertEquals(OptimizedSelectionStatus.FALLBACK_TO_FRESH_VALIDATION, transformGap.status)
    }

    @Test
    fun `content-addressed project state deduplicates unchanged files across iterations and restores cleanly`(@TempDir temp: Path) {
        val store = LocalFileStore(temp.resolve("cas-store"))
        val cas = ContentAddressedProjectStateAdapter(store)
        val producerWs = temp.resolve("producer")
        val classesDir = producerWs.resolve("app/build/classes")
        Files.createDirectories(classesDir)

        // Create 10 class files of 4 KB each (40 KB total)
        for (i in 1..10) {
            Files.write(classesDir.resolve("Clazz$i.class"), ByteArray(4096) { (i * 7).toByte() })
        }
        val iter1 = cas.captureDirectory(producerWs, "app/build/classes")
        assertEquals(10, iter1.totalFiles)
        assertEquals(10, iter1.newlyUploadedObjects)
        assertEquals(0, iter1.deduplicatedObjects)

        // Iteration 2: only 2 of 10 files change (80% unchanged -> 80% byte deduplication!)
        Files.write(classesDir.resolve("Clazz1.class"), ByteArray(4096) { 99 })
        Files.write(classesDir.resolve("Clazz2.class"), ByteArray(4096) { 98 })
        val iter2 = cas.captureDirectory(producerWs, "app/build/classes")
        assertEquals(10, iter2.totalFiles)
        assertEquals(2, iter2.newlyUploadedObjects)
        assertEquals(8, iter2.deduplicatedObjects)
        assertTrue(iter2.dedupRatio >= 0.79, "Expected >=79% dedup ratio, got ${iter2.dedupRatio}")
        assertEquals(8192L, iter2.newlyUploadedBytes)

        // Restore into clean consumer workspace and verify all 10 files match exactly
        val consumerWs = temp.resolve("consumer")
        Files.createDirectories(consumerWs)
        val restoredCount = cas.restoreDirectory(consumerWs, iter2.manifestDigest)
        assertEquals(10, restoredCount)
        assertEquals(99.toByte(), Files.readAllBytes(consumerWs.resolve("app/build/classes/Clazz1.class"))[0])
        assertEquals(21.toByte(), Files.readAllBytes(consumerWs.resolve("app/build/classes/Clazz3.class"))[0])
    }

    @Test
    fun `selective restore estimator weighs critical-path savings against transfer and coherence`() {
        val worthIt = SelectiveRestoreEstimator.evaluate(
            transferBytes = 50L * 1024 * 1024, // 50 MB
            effectiveThroughputBytesPerSec = 100L * 1024 * 1024, // 100 MB/s -> 500ms transfer
            verifyAndUnpackMs = 400L,
            measuredCriticalPathAvoidedMs = 8000L,
            dependencyClosureCoherent = true
        )
        assertEquals(RestoreRecommendation.RESTORE_FULL_PROFILE, worthIt.recommendation)
        assertEquals(7100L, worthIt.netGainMs)

        val tooSlow = SelectiveRestoreEstimator.evaluate(
            transferBytes = 200L * 1024 * 1024,
            effectiveThroughputBytesPerSec = 10L * 1024 * 1024, // 20s transfer
            verifyAndUnpackMs = 2000L,
            measuredCriticalPathAvoidedMs = 5000L,
            dependencyClosureCoherent = true
        )
        assertEquals(RestoreRecommendation.SKIP_RESTORE_USE_NORMAL_BUILD, tooSlow.recommendation)

        val incoherent = SelectiveRestoreEstimator.evaluate(
            transferBytes = 1024,
            effectiveThroughputBytesPerSec = 100L * 1024 * 1024,
            verifyAndUnpackMs = 10L,
            measuredCriticalPathAvoidedMs = 10000L,
            dependencyClosureCoherent = false
        )
        assertEquals(RestoreRecommendation.SKIP_RESTORE_USE_NORMAL_BUILD, incoherent.recommendation)
        assertEquals("INCOHERENT_DEPENDENCY_CLOSURE", incoherent.reason)
    }
}
