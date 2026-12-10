package io.github.cdsap.agentbuildreuse.core

import io.github.cdsap.agentbuildreuse.core.cache.StagingCacheStore
import io.github.cdsap.agentbuildreuse.core.model.CacheOrigin
import io.github.cdsap.agentbuildreuse.core.validation.CorruptedBlobException
import io.github.cdsap.agentbuildreuse.core.validation.InvalidIdentifierException
import org.junit.jupiter.api.Assertions.assertArrayEquals
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertNotNull
import org.junit.jupiter.api.Assertions.assertNull
import org.junit.jupiter.api.Assertions.assertThrows
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test
import org.junit.jupiter.api.io.TempDir
import java.nio.file.Files
import java.nio.file.Path
import java.util.concurrent.Callable
import java.util.concurrent.CountDownLatch
import java.util.concurrent.Executors

class StagingCacheStoreTest {

    @Test
    fun `stage, verify, reject corruption, and validate keys`(@TempDir temp: Path) {
        val store = StagingCacheStore(temp)
        val payload = "opaque-native-gradle-cache-tarball".toByteArray()

        val meta = store.stageFromWriter("abcdef0123456789", CacheOrigin.LOCAL_AGENT, "inv-1") { out ->
            out.write(payload)
        }
        assertNotNull(meta)
        val (readMeta, readBytes) = store.readVerified("abcdef0123456789")!!
        assertEquals(meta, readMeta)
        assertArrayEquals(payload, readBytes)

        // Tamper payload on disk -> CorruptedBlobException
        Files.writeString(store.payloadPath("abcdef0123456789"), "corrupted")
        assertThrows(CorruptedBlobException::class.java) {
            store.readVerified("abcdef0123456789")
        }

        // Invalid keys rejected
        listOf("short", "../escape", "a/b/c/d/e/f", "").forEach { bad ->
            assertThrows(InvalidIdentifierException::class.java) {
                store.validateCacheKey(bad)
            }
        }
    }

    @Test
    fun `enforces max entry size and quota eviction while protecting pinned keys`(@TempDir temp: Path) {
        val store = StagingCacheStore(temp, maxEntrySizeBytes = 100, maxTotalBytes = 150)

        // Entry over maxEntrySizeBytes is declined cleanly
        val tooLarge = store.stageFromWriter("toolarge12345678", CacheOrigin.LOCAL_AGENT, "inv-1") { out ->
            out.write(ByteArray(101) { 1 })
        }
        assertNull(tooLarge)
        assertNull(store.readVerified("toolarge12345678"))

        // Stage key1 (80 bytes) and pin it for an unpublished checkpoint
        assertNotNull(store.stageFromWriter("pinnedkey0000001", CacheOrigin.LOCAL_AGENT, "inv-1") { it.write(ByteArray(80) { 2 }) })
        store.pinCheckpointKeys("cp-1", listOf("pinnedkey0000001"))

        // Stage key2 (60 bytes) -> total 140 <= 150
        assertNotNull(store.stageFromWriter("unpinnedkey00002", CacheOrigin.LOCAL_AGENT, "inv-2") { it.write(ByteArray(60) { 3 }) })

        // Stage key3 (60 bytes) -> total 200 > 150 -> evicts unpinnedkey00002, preserves pinnedkey0000001!
        assertNotNull(store.stageFromWriter("newestkey0000003", CacheOrigin.LOCAL_AGENT, "inv-3") { it.write(ByteArray(60) { 4 }) })

        assertNotNull(store.readVerified("pinnedkey0000001"), "Pinned key must not be evicted")
        assertNull(store.readVerified("unpinnedkey00002"), "Unpinned oldest key should be evicted")
        assertNotNull(store.readVerified("newestkey0000003"))

        store.unpinCheckpoint("cp-1")
        assertTrue(store.pinnedKeys().isEmpty())
    }

    @Test
    fun `concurrent stores do not expose corrupt entries`(@TempDir temp: Path) {
        val store = StagingCacheStore(temp)
        val threads = 12
        val pool = Executors.newFixedThreadPool(threads)
        val gate = CountDownLatch(1)
        try {
            val payload = "concurrent-native-entry".repeat(128).toByteArray()
            val futures = (0 until threads).map { i ->
                pool.submit(Callable {
                    gate.await()
                    val sharedKey = "sharedkey00000001"
                    val uniqueKey = "uniquekey000000$i"
                    store.stageFromWriter(sharedKey, CacheOrigin.LOCAL_AGENT, "inv-$i") { it.write(payload) }
                    store.stageFromWriter(uniqueKey, CacheOrigin.LOCAL_AGENT, "inv-$i") { it.write("u-$i".toByteArray()) }
                    assertArrayEquals(payload, store.readVerified(sharedKey)!!.second)
                    assertArrayEquals("u-$i".toByteArray(), store.readVerified(uniqueKey)!!.second)
                })
            }
            gate.countDown()
            futures.forEach { it.get() }
        } finally {
            pool.shutdownNow()
        }
    }
}
