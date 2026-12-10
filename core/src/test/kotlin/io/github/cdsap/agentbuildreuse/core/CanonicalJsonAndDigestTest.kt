package io.github.cdsap.agentbuildreuse.core

import io.github.cdsap.agentbuildreuse.core.digest.Digests
import io.github.cdsap.agentbuildreuse.core.json.CanonicalJson
import io.github.cdsap.agentbuildreuse.core.model.CacheEntry
import io.github.cdsap.agentbuildreuse.core.model.CacheOrigin
import io.github.cdsap.agentbuildreuse.core.model.Checkpoint
import io.github.cdsap.agentbuildreuse.core.model.CompatibilityRequirements
import io.github.cdsap.agentbuildreuse.core.model.SourceState
import io.github.cdsap.agentbuildreuse.core.model.StateArtifact
import io.github.cdsap.agentbuildreuse.core.model.StateArtifactKind
import io.github.cdsap.agentbuildreuse.core.model.TrustPolicy
import io.github.cdsap.agentbuildreuse.core.validation.UnsupportedSchemaVersionException
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertNotEquals
import org.junit.jupiter.api.Assertions.assertThrows
import org.junit.jupiter.api.Test
import org.junit.jupiter.api.io.TempDir
import java.io.ByteArrayInputStream
import java.nio.file.Files
import java.nio.file.Path

class CanonicalJsonAndDigestTest {

    @Test
    fun `manifest serialization and digest are deterministic across map orders and round trips`() {
        val cpA = sampleCheckpoint(
            pluginVersions = linkedMapOf("kotlin" to "2.1.10", "agp" to "8.9.0")
        )
        val cpB = sampleCheckpoint(
            pluginVersions = linkedMapOf("agp" to "8.9.0", "kotlin" to "2.1.10")
        )

        val jsonA = CanonicalJson.encodeCanonical(Checkpoint.serializer(), cpA)
        val jsonB = CanonicalJson.encodeCanonical(Checkpoint.serializer(), cpB)
        assertEquals(jsonA, jsonB)
        assertEquals(
            CanonicalJson.manifestDigest(Checkpoint.serializer(), cpA),
            CanonicalJson.manifestDigest(Checkpoint.serializer(), cpB)
        )

        val decoded = CanonicalJson.decodeVersioned(Checkpoint.serializer(), jsonA)
        assertEquals(cpA, decoded)
        assertEquals(jsonA, CanonicalJson.encodeCanonical(Checkpoint.serializer(), decoded))
    }

    @Test
    fun `unsupported schema versions are rejected`() {
        val v2Json = CanonicalJson.encodeCanonical(Checkpoint.serializer(), sampleCheckpoint())
            .replace("\"schemaVersion\":1", "\"schemaVersion\":2")

        val ex = assertThrows(UnsupportedSchemaVersionException::class.java) {
            CanonicalJson.decodeVersioned(Checkpoint.serializer(), v2Json)
        }
        assertEquals(2, ex.foundVersion)
        assertEquals(1, ex.supportedVersion)

        val missingVersion = "{\"checkpointId\":\"cp-1\"}"
        val exMissing = assertThrows(UnsupportedSchemaVersionException::class.java) {
            CanonicalJson.decodeVersioned(Checkpoint.serializer(), missingVersion)
        }
        assertEquals(null, exMissing.foundVersion)
    }

    @Test
    fun `streaming digest matches byte digest`() {
        val payload = "hello agent-build-reuse".repeat(1000).toByteArray()
        val fromBytes = Digests.sha256(payload)
        val (fromStream, size) = Digests.sha256Stream(ByteArrayInputStream(payload))
        assertEquals(fromBytes, fromStream)
        assertEquals(payload.size.toLong(), size)
    }

    @Test
    fun `relative directory digest is identical across different checkout paths`(@TempDir temp: Path) {
        val dirA = temp.resolve("workspace-alpha/sub")
        val dirB = temp.resolve("completely-different-path/checkout")
        listOf(dirA, dirB).forEach { root ->
            Files.createDirectories(root.resolve("nested"))
            Files.writeString(root.resolve("a.txt"), "alpha")
            Files.writeString(root.resolve("nested/b.txt"), "beta")
        }

        assertEquals(Digests.sha256RelativeDirectory(dirA), Digests.sha256RelativeDirectory(dirB))

        Files.writeString(dirB.resolve("nested/b.txt"), "gamma")
        assertNotEquals(Digests.sha256RelativeDirectory(dirA), Digests.sha256RelativeDirectory(dirB))
    }

    companion object {
        fun sampleCheckpoint(
            checkpointId: String = "cp-001",
            repositoryId: String = "cdsap/sample-repo",
            namespace: String = "default",
            pluginVersions: Map<String, String> = mapOf("kotlin" to "2.1.10"),
            logicalPath: String = "app/build/libs/app.jar",
            blobDigest: String = Digests.sha256("jar-bytes")
        ): Checkpoint = Checkpoint(
            checkpointId = checkpointId,
            repositoryId = repositoryId,
            namespace = namespace,
            sourceState = SourceState(
                gitTreeSha = "a".repeat(40),
                headCommitSha = "b".repeat(40),
                externalInputsDigest = Digests.sha256("no-external-inputs")
            ),
            selectedInvocationIds = listOf("inv-1"),
            requestedTaskCoverage = listOf(":app:assemble"),
            cacheEntries = listOf(
                CacheEntry(
                    nativeKey = "nativekey0123456789abcdef",
                    payloadDigest = Digests.sha256("cache-entry"),
                    sizeBytes = 11,
                    origin = CacheOrigin.LOCAL_AGENT,
                    invocationId = "inv-1"
                )
            ),
            stateArtifacts = listOf(
                StateArtifact(
                    kind = StateArtifactKind.OUTPUT_ARCHIVE,
                    profile = "outputs-only",
                    logicalPath = logicalPath,
                    blobDigest = blobDigest,
                    sizeBytes = 9,
                    compatibility = CompatibilityRequirements(
                        gradleVersion = "9.7.1",
                        javaMajorVersion = "17",
                        javaVendor = "Eclipse Adoptium",
                        osFamily = "linux",
                        osArch = "amd64",
                        pluginVersions = pluginVersions
                    )
                )
            ),
            trustPolicy = TrustPolicy(
                producerIdentity = "agent-ci-1"
            ),
            createdAt = "2026-12-10T00:00:00Z"
        )
    }
}
