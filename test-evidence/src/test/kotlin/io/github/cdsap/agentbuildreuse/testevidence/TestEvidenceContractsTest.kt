package io.github.cdsap.agentbuildreuse.testevidence

import io.github.cdsap.agentbuildreuse.core.digest.Digests
import io.github.cdsap.agentbuildreuse.core.json.CanonicalJson
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Test

class TestEvidenceContractsTest {
    @Test
    fun `test attestation reference round trips canonically`() {
        val ref = TestAttestationReference(
            checkpointId = "cp-1",
            taskPath = ":app:test",
            manifestDigest = Digests.sha256("test-manifest"),
            eligibleClassCount = 3
        )
        val json = CanonicalJson.encodeCanonical(TestAttestationReference.serializer(), ref)
        val decoded = CanonicalJson.decodeVersioned(TestAttestationReference.serializer(), json)
        assertEquals(ref, decoded)
    }
}
