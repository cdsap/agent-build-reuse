package io.github.cdsap.agentbuildreuse.testevidence

import io.github.cdsap.agentbuildreuse.core.model.SchemaVersions
import kotlinx.serialization.Serializable

/**
 * Separate optional adapter contract for integrating cdsap/agent-test-reuse attestations (ABR-10).
 * Not depended on by :core or the MVP build-reuse pipeline.
 */
@Serializable
data class TestAttestationReference(
    val schemaVersion: Int = SchemaVersions.V1,
    val checkpointId: String,
    val taskPath: String,
    val manifestDigest: String,
    val eligibleClassCount: Int
)

interface TestEvidenceAdapter {
    fun attachToCheckpoint(checkpointId: String, reference: TestAttestationReference)
    fun resolveReferences(checkpointId: String): List<TestAttestationReference>
}
