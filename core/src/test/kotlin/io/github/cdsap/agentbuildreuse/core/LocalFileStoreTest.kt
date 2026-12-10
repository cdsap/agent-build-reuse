package io.github.cdsap.agentbuildreuse.core

import io.github.cdsap.agentbuildreuse.core.digest.Digests
import io.github.cdsap.agentbuildreuse.core.json.CanonicalJson
import io.github.cdsap.agentbuildreuse.core.model.Checkpoint
import io.github.cdsap.agentbuildreuse.core.model.CommitBinding
import io.github.cdsap.agentbuildreuse.core.storage.LocalFileStore
import io.github.cdsap.agentbuildreuse.core.validation.ArtifactConflictException
import io.github.cdsap.agentbuildreuse.core.validation.CorruptedBlobException
import io.github.cdsap.agentbuildreuse.core.validation.InvalidLogicalPathException
import io.github.cdsap.agentbuildreuse.core.validation.InvalidNamespaceException
import io.github.cdsap.agentbuildreuse.core.validation.UnsupportedSchemaVersionException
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

class LocalFileStoreTest {

    @Test
    fun `blob put get verify and corruption detection`(@TempDir temp: Path) {
        val store = LocalFileStore(temp)
        val payload = "immutable blob content".toByteArray()

        val ref1 = store.put(payload)
        val ref2 = store.put(payload)
        assertEquals(ref1, ref2)
        assertTrue(store.exists(ref1.digest))
        assertTrue(store.verify(ref1.digest))
        assertArrayEquals(payload, store.get(ref1.digest))

        // Corrupt the stored blob on disk
        Files.writeString(store.blobPath(ref1.digest), "tampered content")
        assertThrows(CorruptedBlobException::class.java) {
            store.get(ref1.digest)
        }
        assertThrows(CorruptedBlobException::class.java) {
            store.verify(ref1.digest)
        }
    }

    @Test
    fun `checkpoint publish read immutability and commit binding`(@TempDir temp: Path) {
        val store = LocalFileStore(temp)
        val cp = CanonicalJsonAndDigestTest.sampleCheckpoint()

        val digest1 = store.publishCheckpoint(cp)
        val digest2 = store.publishCheckpoint(cp)
        assertEquals(digest1, digest2)

        val read = store.readCheckpoint(cp.repositoryId, cp.namespace, cp.checkpointId)
        assertEquals(cp, read)
        assertEquals(digest1, store.checkpointDigest(cp.repositoryId, cp.namespace, cp.checkpointId))

        // Different content under the same immutable checkpointId is rejected
        val conflicting = cp.copy(createdAt = "2026-12-10T01:00:00Z")
        assertThrows(ArtifactConflictException::class.java) {
            store.publishCheckpoint(conflicting)
        }

        val binding = CommitBinding(
            repositoryId = cp.repositoryId,
            namespace = cp.namespace,
            commitSha = "1".repeat(40),
            treeSha = "a".repeat(40),
            checkpointId = cp.checkpointId,
            checkpointDigest = digest1,
            revision = 1,
            publishedAt = "2026-12-10T00:01:00Z"
        )
        store.bindCommit(binding)

        assertEquals(binding, store.findByCommit(cp.repositoryId, cp.namespace, "1".repeat(40)))
        assertEquals(binding, store.findByTree(cp.repositoryId, cp.namespace, "a".repeat(40)))
        assertEquals(cp, store.resolveCheckpointByCommit(cp.repositoryId, cp.namespace, "1".repeat(40)))
        assertNull(store.findByCommit(cp.repositoryId, cp.namespace, "2".repeat(40)))

        // CAS update works with expectedPreviousRevision = 1, rejects wrong expected revision
        val cp2 = CanonicalJsonAndDigestTest.sampleCheckpoint(checkpointId = "cp-002")
        val digestCp2 = store.publishCheckpoint(cp2)
        val updatedBinding = binding.copy(
            checkpointId = cp2.checkpointId,
            checkpointDigest = digestCp2,
            revision = 2,
            publishedAt = "2026-12-10T00:02:00Z"
        )
        assertThrows(ArtifactConflictException::class.java) {
            store.bindCommit(updatedBinding, expectedPreviousRevision = 99)
        }
        store.bindCommit(updatedBinding, expectedPreviousRevision = 1)
        assertEquals(cp2, store.resolveCheckpointByCommit(cp.repositoryId, cp.namespace, "1".repeat(40)))
    }

    @Test
    fun `invalid namespace logical path and unsupported schema are rejected`(@TempDir temp: Path) {
        val store = LocalFileStore(temp)

        assertThrows(InvalidNamespaceException::class.java) {
            store.publishCheckpoint(CanonicalJsonAndDigestTest.sampleCheckpoint(namespace = "../evil"))
        }
        assertThrows(InvalidLogicalPathException::class.java) {
            store.publishCheckpoint(CanonicalJsonAndDigestTest.sampleCheckpoint(logicalPath = "../escape.jar"))
        }
        assertThrows(UnsupportedSchemaVersionException::class.java) {
            store.publishCheckpoint(CanonicalJsonAndDigestTest.sampleCheckpoint().copy(schemaVersion = 99))
        }

        val cp = CanonicalJsonAndDigestTest.sampleCheckpoint(checkpointId = "cp-tampered")
        store.publishCheckpoint(cp)
        val path = store.checkpointPath(cp.repositoryId, cp.namespace, cp.checkpointId)
        val v99 = Files.readString(path).replace("\"schemaVersion\":1", "\"schemaVersion\":99")
        Files.writeString(path, v99)
        assertThrows(UnsupportedSchemaVersionException::class.java) {
            store.readCheckpoint(cp.repositoryId, cp.namespace, cp.checkpointId)
        }
    }

    @Test
    fun `concurrent writes do not expose partial manifests or overwrite unrelated artifacts`(@TempDir temp: Path) {
        val store = LocalFileStore(temp)
        val threadCount = 16
        val pool = Executors.newFixedThreadPool(threadCount)
        val startGate = CountDownLatch(1)

        try {
            val sharedPayload = "shared-concurrent-blob-payload".repeat(256).toByteArray()
            val sharedCheckpoint = CanonicalJsonAndDigestTest.sampleCheckpoint(
                checkpointId = "cp-shared",
                blobDigest = Digests.sha256(sharedPayload)
            )

            val tasks = (0 until threadCount).map { idx ->
                Callable {
                    startGate.await()
                    val blobRef = store.put(sharedPayload)
                    val uniqueBytes = "unique-blob-$idx".toByteArray()
                    val uniqueRef = store.put(uniqueBytes)
                    val sharedDigest = store.publishCheckpoint(sharedCheckpoint)
                    val uniqueCp = CanonicalJsonAndDigestTest.sampleCheckpoint(
                        checkpointId = "cp-unique-$idx",
                        blobDigest = uniqueRef.digest
                    )
                    val uniqueDigest = store.publishCheckpoint(uniqueCp)

                    // Concurrent reads must always see complete, valid artifacts
                    assertArrayEquals(sharedPayload, store.get(blobRef.digest))
                    assertArrayEquals(uniqueBytes, store.get(uniqueRef.digest))
                    assertEquals(sharedCheckpoint, store.readCheckpoint(sharedCheckpoint.repositoryId, sharedCheckpoint.namespace, sharedCheckpoint.checkpointId))
                    assertEquals(uniqueCp, store.readCheckpoint(uniqueCp.repositoryId, uniqueCp.namespace, uniqueCp.checkpointId))
                    Triple(sharedDigest, uniqueDigest, uniqueRef.digest)
                }
            }

            val futures = tasks.map { pool.submit(it) }
            startGate.countDown()
            val results = futures.map { it.get() }

            // All shared digests identical, all unique artifacts intact
            assertEquals(1, results.map { it.first }.toSet().size)
            assertEquals(threadCount, results.map { it.second }.toSet().size)
            for (idx in 0 until threadCount) {
                val read = store.readCheckpoint(sharedCheckpoint.repositoryId, sharedCheckpoint.namespace, "cp-unique-$idx")
                assertNotNull(read)
                assertEquals("cp-unique-$idx", read!!.checkpointId)
            }

            // No leaked .tmp/.part files left in store
            val leakedTempFiles = Files.walk(temp).use { stream ->
                stream.filter { it.fileName.toString().endsWith(".tmp") || it.fileName.toString().endsWith(".part") }
                    .toList()
            }
            assertTrue(leakedTempFiles.isEmpty(), "Expected no leaked temp files, found: $leakedTempFiles")
        } finally {
            pool.shutdownNow()
        }
    }
}
