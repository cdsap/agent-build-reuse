package io.github.cdsap.agentbuildreuse.projectstate

import io.github.cdsap.agentbuildreuse.core.remote.HttpRemoteCheckpointStore
import io.github.cdsap.agentbuildreuse.core.remote.ScopedHttpCheckpointServer
import io.github.cdsap.agentbuildreuse.core.remote.ScopedToken
import io.github.cdsap.agentbuildreuse.core.remote.TokenRole
import io.github.cdsap.agentbuildreuse.core.remote.UnauthorizedStoreAccessException
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertThrows
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test
import org.junit.jupiter.api.io.TempDir
import java.nio.file.Files
import java.nio.file.Path

class RemoteCasBatchIntegrationTest {

    @Test
    fun `batched CAS endpoint deduplicates 80 percent of unchanged files in a single missing query over HTTP`(@TempDir temp: Path) {
        val repoId = "cdsap/cas-remote-demo"
        val prodToken = ScopedToken("prod-tok", "agent", repoId, "default", setOf(TokenRole.PRODUCER_WRITE))
        val ciToken = ScopedToken("ci-tok", "ci-runner", repoId, "default", setOf(TokenRole.CI_READ))

        val server = ScopedHttpCheckpointServer(temp.resolve("remote-store"), listOf(prodToken, ciToken))
        try {
            val prodStore = HttpRemoteCheckpointStore(server.baseUrl, repoId, "default", prodToken.token)
            val ciStore = HttpRemoteCheckpointStore(server.baseUrl, repoId, "default", ciToken.token)
            val prodCas = ContentAddressedProjectStateAdapter(prodStore)
            val ciCas = ContentAddressedProjectStateAdapter(ciStore)

            val producerWs = temp.resolve("producer-ws")
            val classesDir = producerWs.resolve("app/build/classes")
            Files.createDirectories(classesDir)
            Files.createDirectories(classesDir.resolve("empty-sub"))
            for (i in 1..10) {
                Files.writeString(classesDir.resolve("Cls$i.class"), "bytecode-v1-$i-" + "x".repeat(512))
            }

            // Iteration 1: 10 new files -> 1 POST /cas/missing + 10 blob PUTs + 1 manifest PUT, ZERO HEADs
            val iter1 = prodCas.captureDirectory(producerWs, "app/build/classes")
            assertEquals(10, iter1.totalFiles)
            assertEquals(10, iter1.newlyUploadedObjects)
            assertEquals(0, iter1.deduplicatedObjects)

            // Mutate only 2 of 10 files (20% churn, 80% unchanged)
            val auditBeforeIter2 = server.auditLog.size
            Files.writeString(classesDir.resolve("Cls1.class"), "bytecode-v2-1-" + "y".repeat(512))
            Files.writeString(classesDir.resolve("Cls2.class"), "bytecode-v2-2-" + "z".repeat(512))

            val iter2 = prodCas.captureDirectory(producerWs, "app/build/classes")
            assertEquals(10, iter2.totalFiles)
            assertEquals(2, iter2.newlyUploadedObjects)
            assertEquals(8, iter2.deduplicatedObjects)
            assertTrue(iter2.dedupRatio >= 0.79, "Expected >=79% dedup ratio, got ${iter2.dedupRatio}")

            val iter2Calls = server.auditLog.subList(auditBeforeIter2, server.auditLog.size)
            val missingPosts = iter2Calls.filter { it.method == "POST" && it.path.endsWith("/cas/missing") }
            val headCalls = iter2Calls.filter { it.method == "HEAD" }
            val putCalls = iter2Calls.filter { it.method == "PUT" }
            assertEquals(1, missingPosts.size, "Expected single batched POST /cas/missing")
            assertEquals(0, headCalls.size, "Expected zero individual HEAD calls when BatchBlobPresenceStore is active")
            // 2 mutated file blobs + 1 new tree manifest blob
            assertEquals(3, putCalls.size, "Expected only 2 new file PUTs + 1 manifest PUT, got: $putCalls")

            // CI read-only token restores exact tree (including empty directory)
            val ciWs = temp.resolve("ci-ws")
            Files.createDirectories(ciWs)
            val restoredCount = ciCas.restoreDirectory(ciWs, iter2.manifestDigest)
            assertEquals(10, restoredCount)
            assertEquals(
                Files.readString(classesDir.resolve("Cls1.class")),
                Files.readString(ciWs.resolve("app/build/classes/Cls1.class"))
            )
            assertTrue(Files.isDirectory(ciWs.resolve("app/build/classes/empty-sub")))

            // CI read-only token cannot PUT to CAS
            assertThrows(UnauthorizedStoreAccessException::class.java) {
                ciStore.put("unauthorized-write".toByteArray())
            }
        } finally {
            server.close()
        }
    }
}
