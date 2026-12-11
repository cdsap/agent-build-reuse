package io.github.cdsap.agentbuildreuse.core

import io.github.cdsap.agentbuildreuse.core.digest.Digests
import io.github.cdsap.agentbuildreuse.core.model.CommitBinding
import io.github.cdsap.agentbuildreuse.core.remote.HttpRemoteCheckpointStore
import io.github.cdsap.agentbuildreuse.core.remote.IncompleteCheckpointException
import io.github.cdsap.agentbuildreuse.core.remote.ScopedHttpCheckpointServer
import io.github.cdsap.agentbuildreuse.core.remote.ScopedToken
import io.github.cdsap.agentbuildreuse.core.remote.TokenRole
import io.github.cdsap.agentbuildreuse.core.remote.UnauthorizedStoreAccessException
import io.github.cdsap.agentbuildreuse.core.remote.UntrustedManifestException
import io.github.cdsap.agentbuildreuse.core.validation.CorruptedBlobException
import org.junit.jupiter.api.Assertions.assertArrayEquals
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertThrows
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test
import org.junit.jupiter.api.io.TempDir
import java.nio.file.Files
import java.nio.file.Path

class RemoteCheckpointStoreTest {

    @Test
    fun `enforces scoped tokens, complete-before-publish, HMAC signing, and blob integrity`(@TempDir temp: Path) {
        val signingSecret = "infra-hmac-signing-key-v1"
        val repoA = "cdsap/repo-a"
        val repoB = "cdsap/repo-b"

        val producerToken = ScopedToken("tok-producer", "agent-1", repoA, "default", setOf(TokenRole.PRODUCER_WRITE, TokenRole.PROMOTER_BIND))
        val ciReadToken = ScopedToken("tok-ci-read", "ci-runner", repoA, "default", setOf(TokenRole.CI_READ))
        val wrongRepoToken = ScopedToken("tok-wrong-repo", "fork-pr", repoB, "default", setOf(TokenRole.PRODUCER_WRITE, TokenRole.PROMOTER_BIND))

        ScopedHttpCheckpointServer(
            storageDir = temp.resolve("server-store"),
            tokens = listOf(producerToken, ciReadToken, wrongRepoToken),
            signingSecret = signingSecret
        ).use { server ->
            val producer = HttpRemoteCheckpointStore(server.baseUrl, repoA, "default", producerToken.token, signingSecret)
            val ciReader = HttpRemoteCheckpointStore(server.baseUrl, repoA, "default", ciReadToken.token, signingSecret)
            val wrongRepo = HttpRemoteCheckpointStore(server.baseUrl, repoA, "default", wrongRepoToken.token, signingSecret)
            val wrongSecretReader = HttpRemoteCheckpointStore(server.baseUrl, repoA, "default", ciReadToken.token, "wrong-secret")

            val blobBytes = "artifact-zip-payload".toByteArray()
            val missingBlobCp = CanonicalJsonAndDigestTest.sampleCheckpoint(
                checkpointId = "cp-remote-1",
                repositoryId = repoA,
                blobDigest = Digests.sha256(blobBytes)
            )

            // 1. Publishing checkpoint BEFORE uploading referenced blob fails with IncompleteCheckpointException (412)!
            assertThrows(IncompleteCheckpointException::class.java) {
                producer.publishCheckpoint(missingBlobCp)
            }

            // 2. CI read-only token cannot PUT blobs or publish checkpoints (403)
            assertThrows(UnauthorizedStoreAccessException::class.java) {
                ciReader.put(blobBytes)
            }
            // 3. Wrong-repo token (e.g., untrusted fork) cannot write to repoA (403)
            assertThrows(UnauthorizedStoreAccessException::class.java) {
                wrongRepo.put(blobBytes)
            }

            // 4. Trusted producer uploads blob, then publishes signed checkpoint & binds commit
            val ref = producer.put(blobBytes)
            val cpDigest = producer.publishCheckpoint(missingBlobCp)
            val binding = CommitBinding(
                repositoryId = repoA,
                namespace = "default",
                commitSha = "1".repeat(40),
                treeSha = "a".repeat(40),
                checkpointId = missingBlobCp.checkpointId,
                checkpointDigest = cpDigest,
                revision = 1,
                publishedAt = "2026-12-10T00:00:00Z"
            )
            producer.bindCommit(binding)

            // 5. CI read-only consumer resolves checkpoint & downloads verified blob
            val resolved = ciReader.resolveCheckpointByCommit(repoA, "default", "1".repeat(40))
            assertEquals(missingBlobCp, resolved)
            assertArrayEquals(blobBytes, ciReader.get(ref.digest))
            assertTrue(ciReader.exists(ref.digest))

            // 6. Forged / wrong signing secret is rejected as UntrustedManifestException!
            assertThrows(UntrustedManifestException::class.java) {
                wrongSecretReader.readCheckpoint(repoA, "default", missingBlobCp.checkpointId)
            }

            // 7. Corrupted blob on remote server is detected on CI read
            Files.writeString(server.localStore.blobPath(ref.digest), "corrupted-on-disk")
            assertThrows(CorruptedBlobException::class.java) {
                ciReader.get(ref.digest)
            }

            assertTrue(server.auditLog.isNotEmpty(), "Server must record audit log entries")
        }
    }
}
