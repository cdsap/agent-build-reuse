package io.github.cdsap.agentbuildreuse.core.storage

import io.github.cdsap.agentbuildreuse.core.model.SchemaVersions
import kotlinx.serialization.Serializable

@Serializable
data class BatchMissingRequest(
    val schemaVersion: Int = SchemaVersions.V1,
    val digests: List<String>
)

@Serializable
data class BatchMissingResponse(
    val schemaVersion: Int = SchemaVersions.V1,
    val missingDigests: List<String>
)

/**
 * Optional extension of [BlobStore] supporting single-round-trip batched existence queries
 * for content-addressed project state uploads (ABR-11 / ABR-17).
 */
interface BatchBlobPresenceStore : BlobStore {
    fun findMissing(digests: Collection<String>): Set<String>
}
