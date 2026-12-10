package io.github.cdsap.agentbuildreuse.core.storage

import io.github.cdsap.agentbuildreuse.core.model.Checkpoint
import io.github.cdsap.agentbuildreuse.core.model.CommitBinding
import java.io.InputStream

data class BlobRef(
    val digest: String,
    val sizeBytes: Long
)

interface BlobStore {
    fun put(stream: InputStream): BlobRef
    fun put(bytes: ByteArray): BlobRef
    fun get(digest: String): ByteArray?
    fun exists(digest: String): Boolean
    fun verify(digest: String): Boolean
}

interface ManifestStore {
    fun publishCheckpoint(checkpoint: Checkpoint): String
    fun readCheckpoint(repositoryId: String, namespace: String, checkpointId: String): Checkpoint?
    fun checkpointDigest(repositoryId: String, namespace: String, checkpointId: String): String?
}

interface CheckpointLookup {
    fun bindCommit(binding: CommitBinding, expectedPreviousRevision: Long? = null): CommitBinding
    fun findByCommit(repositoryId: String, namespace: String, commitSha: String): CommitBinding?
    fun findByTree(repositoryId: String, namespace: String, treeSha: String): CommitBinding?
    fun resolveCheckpointByCommit(repositoryId: String, namespace: String, commitSha: String): Checkpoint?
}
