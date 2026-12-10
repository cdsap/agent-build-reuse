package io.github.cdsap.agentbuildreuse.core.storage

import io.github.cdsap.agentbuildreuse.core.digest.Digests
import io.github.cdsap.agentbuildreuse.core.json.CanonicalJson
import io.github.cdsap.agentbuildreuse.core.model.Checkpoint
import io.github.cdsap.agentbuildreuse.core.model.CommitBinding
import io.github.cdsap.agentbuildreuse.core.model.SchemaVersions
import io.github.cdsap.agentbuildreuse.core.validation.ArtifactConflictException
import io.github.cdsap.agentbuildreuse.core.validation.CorruptedBlobException
import io.github.cdsap.agentbuildreuse.core.validation.Identifiers
import io.github.cdsap.agentbuildreuse.core.validation.StorageException
import io.github.cdsap.agentbuildreuse.core.validation.UnsupportedSchemaVersionException
import java.io.ByteArrayInputStream
import java.io.InputStream
import java.nio.charset.StandardCharsets
import java.nio.file.AtomicMoveNotSupportedException
import java.nio.file.FileAlreadyExistsException
import java.nio.file.Files
import java.nio.file.Path
import java.nio.file.StandardCopyOption
import java.security.MessageDigest
import java.util.concurrent.ConcurrentHashMap

class LocalFileStore(
    private val rootDir: Path
) : BlobStore, ManifestStore, CheckpointLookup {

    private val bindingLocks = ConcurrentHashMap<String, Any>()

    override fun put(bytes: ByteArray): BlobRef = put(ByteArrayInputStream(bytes))

    override fun put(stream: InputStream): BlobRef {
        val stagingDir = rootDir.resolve("blobs").resolve(".staging")
        Files.createDirectories(stagingDir)
        val tempFile = Files.createTempFile(stagingDir, "blob-", ".tmp")
        try {
            val md = MessageDigest.getInstance("SHA-256")
            var totalBytes = 0L
            Files.newOutputStream(tempFile).use { out ->
                val buffer = ByteArray(16 * 1024)
                while (true) {
                    val read = stream.read(buffer)
                    if (read <= 0) break
                    md.update(buffer, 0, read)
                    out.write(buffer, 0, read)
                    totalBytes += read
                }
            }
            val hex = md.digest().joinToString("") { "%02x".format(it) }
            val digest = Digests.SHA256_PREFIX + hex
            val target = blobPath(digest)
            Files.createDirectories(target.parent)

            if (Files.exists(target)) {
                val existingDigest = Digests.sha256File(target)
                if (existingDigest != digest) {
                    throw CorruptedBlobException(
                        "Existing blob at $target has mismatched digest $existingDigest (expected $digest)"
                    )
                }
                return BlobRef(digest, totalBytes)
            }

            try {
                moveAtomicNoOverwrite(tempFile, target)
            } catch (_: FileAlreadyExistsException) {
                val existingDigest = Digests.sha256File(target)
                if (existingDigest != digest) {
                    throw CorruptedBlobException(
                        "Concurrent blob at $target has mismatched digest $existingDigest (expected $digest)"
                    )
                }
            }
            return BlobRef(digest, totalBytes)
        } finally {
            Files.deleteIfExists(tempFile)
        }
    }

    override fun get(digest: String): ByteArray? {
        Digests.requireValidSha256(digest)
        val path = blobPath(digest)
        if (!Files.exists(path)) return null
        val bytes = Files.readAllBytes(path)
        val actual = Digests.sha256(bytes)
        if (actual != digest) {
            throw CorruptedBlobException("Blob $digest failed integrity check (actual: $actual)")
        }
        return bytes
    }

    override fun exists(digest: String): Boolean {
        Digests.requireValidSha256(digest)
        return Files.exists(blobPath(digest))
    }

    override fun verify(digest: String): Boolean {
        Digests.requireValidSha256(digest)
        val path = blobPath(digest)
        if (!Files.exists(path)) return false
        val actual = Digests.sha256File(path)
        if (actual != digest) {
            throw CorruptedBlobException("Blob $digest failed integrity check (actual: $actual)")
        }
        return true
    }

    override fun publishCheckpoint(checkpoint: Checkpoint): String {
        validateCheckpoint(checkpoint)
        val canonicalJson = CanonicalJson.encodeCanonical(Checkpoint.serializer(), checkpoint)
        val payloadBytes = canonicalJson.toByteArray(StandardCharsets.UTF_8)
        val digest = Digests.sha256(payloadBytes)

        val target = checkpointPath(checkpoint.repositoryId, checkpoint.namespace, checkpoint.checkpointId)
        Files.createDirectories(target.parent)
        writeImmutableFile(target, payloadBytes, "checkpoint '${checkpoint.checkpointId}'")
        return digest
    }

    override fun readCheckpoint(
        repositoryId: String,
        namespace: String,
        checkpointId: String
    ): Checkpoint? {
        Identifiers.requireValidRepositoryId(repositoryId)
        Identifiers.requireValidNamespace(namespace)
        Identifiers.requireValidId("checkpointId", checkpointId)

        val target = checkpointPath(repositoryId, namespace, checkpointId)
        if (!Files.exists(target)) return null

        val content = Files.readString(target, StandardCharsets.UTF_8)
        val checkpoint = CanonicalJson.decodeVersioned(Checkpoint.serializer(), content, SchemaVersions.V1)
        validateCheckpoint(checkpoint)
        if (checkpoint.repositoryId != repositoryId ||
            checkpoint.namespace != namespace ||
            checkpoint.checkpointId != checkpointId
        ) {
            throw StorageException(
                "Manifest identity mismatch at $target: found ${checkpoint.repositoryId}/${checkpoint.namespace}/${checkpoint.checkpointId}"
            )
        }
        return checkpoint
    }

    override fun checkpointDigest(
        repositoryId: String,
        namespace: String,
        checkpointId: String
    ): String? {
        val checkpoint = readCheckpoint(repositoryId, namespace, checkpointId) ?: return null
        return CanonicalJson.manifestDigest(Checkpoint.serializer(), checkpoint)
    }

    override fun bindCommit(binding: CommitBinding, expectedPreviousRevision: Long?): CommitBinding {
        validateCommitBinding(binding)
        val lockKey = "${binding.repositoryId}|${binding.namespace}|${binding.commitSha}"
        val lock = bindingLocks.computeIfAbsent(lockKey) { Any() }

        synchronized(lock) {
            val commitTarget = commitBindingPath(binding.repositoryId, binding.namespace, binding.commitSha)
            Files.createDirectories(commitTarget.parent)

            val existing = if (Files.exists(commitTarget)) {
                val content = Files.readString(commitTarget, StandardCharsets.UTF_8)
                CanonicalJson.decodeVersioned(CommitBinding.serializer(), content, SchemaVersions.V1)
            } else {
                null
            }

            if (expectedPreviousRevision == null) {
                if (existing != null) {
                    if (existing == binding) {
                        return existing
                    }
                    throw ArtifactConflictException(
                        "Commit ${binding.commitSha} is already bound to checkpoint ${existing.checkpointId} (revision ${existing.revision})"
                    )
                }
            } else {
                if (existing == null || existing.revision != expectedPreviousRevision) {
                    throw ArtifactConflictException(
                        "Compare-and-swap failed for commit ${binding.commitSha}: expected revision $expectedPreviousRevision, found ${existing?.revision}"
                    )
                }
                if (binding.revision != expectedPreviousRevision + 1) {
                    throw ArtifactConflictException(
                        "Next revision must be ${expectedPreviousRevision + 1}, got ${binding.revision}"
                    )
                }
            }

            val payloadBytes = CanonicalJson.encodeCanonical(CommitBinding.serializer(), binding)
                .toByteArray(StandardCharsets.UTF_8)
            writeAtomicReplace(commitTarget, payloadBytes)

            val treeTarget = treeBindingPath(binding.repositoryId, binding.namespace, binding.treeSha)
            Files.createDirectories(treeTarget.parent)
            writeAtomicReplace(treeTarget, payloadBytes)
            return binding
        }
    }

    override fun findByCommit(
        repositoryId: String,
        namespace: String,
        commitSha: String
    ): CommitBinding? {
        Identifiers.requireValidRepositoryId(repositoryId)
        Identifiers.requireValidNamespace(namespace)
        Identifiers.requireValidGitObjectId("commitSha", commitSha)
        val path = commitBindingPath(repositoryId, namespace, commitSha)
        if (!Files.exists(path)) return null
        val content = Files.readString(path, StandardCharsets.UTF_8)
        val binding = CanonicalJson.decodeVersioned(CommitBinding.serializer(), content, SchemaVersions.V1)
        validateCommitBinding(binding)
        return binding
    }

    override fun findByTree(
        repositoryId: String,
        namespace: String,
        treeSha: String
    ): CommitBinding? {
        Identifiers.requireValidRepositoryId(repositoryId)
        Identifiers.requireValidNamespace(namespace)
        Identifiers.requireValidGitObjectId("treeSha", treeSha)
        val path = treeBindingPath(repositoryId, namespace, treeSha)
        if (!Files.exists(path)) return null
        val content = Files.readString(path, StandardCharsets.UTF_8)
        val binding = CanonicalJson.decodeVersioned(CommitBinding.serializer(), content, SchemaVersions.V1)
        validateCommitBinding(binding)
        return binding
    }

    override fun resolveCheckpointByCommit(
        repositoryId: String,
        namespace: String,
        commitSha: String
    ): Checkpoint? {
        val binding = findByCommit(repositoryId, namespace, commitSha) ?: return null
        val checkpoint = readCheckpoint(repositoryId, namespace, binding.checkpointId) ?: return null
        val actualDigest = CanonicalJson.manifestDigest(Checkpoint.serializer(), checkpoint)
        if (actualDigest != binding.checkpointDigest) {
            throw CorruptedBlobException(
                "Checkpoint ${binding.checkpointId} digest mismatch: binding expects ${binding.checkpointDigest}, actual $actualDigest"
            )
        }
        return checkpoint
    }

    fun blobPath(digest: String): Path {
        val hex = Digests.sha256Hex(digest)
        return rootDir.resolve("blobs").resolve("sha256").resolve(hex.substring(0, 2)).resolve(hex)
    }

    fun checkpointPath(repositoryId: String, namespace: String, checkpointId: String): Path =
        rootDir.resolve("manifests")
            .resolve("v${SchemaVersions.V1}")
            .resolve(repoKey(repositoryId))
            .resolve(namespace)
            .resolve("checkpoints")
            .resolve("$checkpointId.json")

    fun commitBindingPath(repositoryId: String, namespace: String, commitSha: String): Path =
        rootDir.resolve("bindings")
            .resolve("v${SchemaVersions.V1}")
            .resolve(repoKey(repositoryId))
            .resolve(namespace)
            .resolve("commits")
            .resolve("$commitSha.json")

    fun treeBindingPath(repositoryId: String, namespace: String, treeSha: String): Path =
        rootDir.resolve("bindings")
            .resolve("v${SchemaVersions.V1}")
            .resolve(repoKey(repositoryId))
            .resolve(namespace)
            .resolve("trees")
            .resolve("$treeSha.json")

    private fun repoKey(repositoryId: String): String =
        Digests.sha256(repositoryId).removePrefix(Digests.SHA256_PREFIX)

    private fun validateCheckpoint(checkpoint: Checkpoint) {
        if (checkpoint.schemaVersion != SchemaVersions.V1) {
            throw UnsupportedSchemaVersionException(checkpoint.schemaVersion, SchemaVersions.V1)
        }
        Identifiers.requireValidRepositoryId(checkpoint.repositoryId)
        Identifiers.requireValidNamespace(checkpoint.namespace)
        Identifiers.requireValidId("checkpointId", checkpoint.checkpointId)
        Digests.requireValidSha256(checkpoint.sourceState.externalInputsDigest)
        checkpoint.sourceState.gitTreeSha?.let { Identifiers.requireValidGitObjectId("gitTreeSha", it) }
        checkpoint.sourceState.headCommitSha?.let { Identifiers.requireValidGitObjectId("headCommitSha", it) }
        checkpoint.cacheEntries.forEach { entry ->
            Identifiers.requireValidId("nativeKey", entry.nativeKey)
            Digests.requireValidSha256(entry.payloadDigest)
        }
        checkpoint.stateArtifacts.forEach { artifact ->
            Identifiers.requireValidLogicalPath(artifact.logicalPath)
            Digests.requireValidSha256(artifact.blobDigest)
        }
    }

    private fun validateCommitBinding(binding: CommitBinding) {
        if (binding.schemaVersion != SchemaVersions.V1) {
            throw UnsupportedSchemaVersionException(binding.schemaVersion, SchemaVersions.V1)
        }
        Identifiers.requireValidRepositoryId(binding.repositoryId)
        Identifiers.requireValidNamespace(binding.namespace)
        Identifiers.requireValidGitObjectId("commitSha", binding.commitSha)
        Identifiers.requireValidGitObjectId("treeSha", binding.treeSha)
        Identifiers.requireValidId("checkpointId", binding.checkpointId)
        Digests.requireValidSha256(binding.checkpointDigest)
    }

    private fun writeImmutableFile(target: Path, bytes: ByteArray, description: String) {
        val tempFile = Files.createTempFile(target.parent, ".tmp-", ".part")
        try {
            Files.write(tempFile, bytes)
            if (Files.exists(target)) {
                val existing = Files.readAllBytes(target)
                if (existing.contentEquals(bytes)) return
                throw ArtifactConflictException("Immutable $description already exists with different content")
            }
            try {
                moveAtomicNoOverwrite(tempFile, target)
            } catch (_: FileAlreadyExistsException) {
                val existing = Files.readAllBytes(target)
                if (!existing.contentEquals(bytes)) {
                    throw ArtifactConflictException("Concurrent conflicting write for immutable $description")
                }
            }
        } finally {
            Files.deleteIfExists(tempFile)
        }
    }

    private fun writeAtomicReplace(target: Path, bytes: ByteArray) {
        val tempFile = Files.createTempFile(target.parent, ".tmp-", ".part")
        try {
            Files.write(tempFile, bytes)
            try {
                Files.move(tempFile, target, StandardCopyOption.ATOMIC_MOVE, StandardCopyOption.REPLACE_EXISTING)
            } catch (_: AtomicMoveNotSupportedException) {
                Files.move(tempFile, target, StandardCopyOption.REPLACE_EXISTING)
            }
        } finally {
            Files.deleteIfExists(tempFile)
        }
    }

    private fun moveAtomicNoOverwrite(source: Path, target: Path) {
        // Atomic link-or-move semantics: Files.createLink fails with FileAlreadyExistsException if target exists,
        // guaranteeing we never silently overwrite an immutable artifact under concurrent writers.
        try {
            Files.createLink(target, source)
            Files.deleteIfExists(source)
        } catch (e: FileAlreadyExistsException) {
            throw e
        } catch (_: UnsupportedOperationException) {
            if (Files.exists(target)) {
                throw FileAlreadyExistsException(target.toString())
            }
            try {
                Files.move(source, target, StandardCopyOption.ATOMIC_MOVE)
            } catch (_: AtomicMoveNotSupportedException) {
                Files.move(source, target)
            }
        }
    }
}
