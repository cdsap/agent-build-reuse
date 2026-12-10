package io.github.cdsap.agentbuildreuse.core.cache

import io.github.cdsap.agentbuildreuse.core.digest.Digests
import io.github.cdsap.agentbuildreuse.core.json.CanonicalJson
import io.github.cdsap.agentbuildreuse.core.model.CacheEntry
import io.github.cdsap.agentbuildreuse.core.model.CacheOrigin
import io.github.cdsap.agentbuildreuse.core.model.SchemaVersions
import io.github.cdsap.agentbuildreuse.core.validation.CorruptedBlobException
import io.github.cdsap.agentbuildreuse.core.validation.InvalidIdentifierException
import kotlinx.serialization.Serializable
import java.io.InputStream
import java.nio.charset.StandardCharsets
import java.nio.file.AtomicMoveNotSupportedException
import java.nio.file.Files
import java.nio.file.Path
import java.nio.file.StandardCopyOption
import java.security.MessageDigest
import java.time.Instant

@Serializable
data class StagedEntryMetadata(
    val schemaVersion: Int = SchemaVersions.V1,
    val nativeKey: String,
    val payloadDigest: String,
    val sizeBytes: Long,
    val origin: CacheOrigin,
    val invocationId: String,
    val storedAt: String
)

@Serializable
data class PinnedKeysManifest(
    val schemaVersion: Int = SchemaVersions.V1,
    val pinnedByCheckpoint: Map<String, List<String>> = emptyMap()
)

class StagingCacheStore(
    val rootDir: Path,
    val maxEntrySizeBytes: Long = 256L * 1024L * 1024L,
    val maxTotalBytes: Long = 2L * 1024L * 1024L * 1024L
) {
    private val entriesDir: Path = rootDir.resolve("entries")
    private val metaDir: Path = rootDir.resolve("meta")
    private val tmpDir: Path = rootDir.resolve(".tmp")
    private val pinsFile: Path = rootDir.resolve("pins.json")

    init {
        Files.createDirectories(entriesDir)
        Files.createDirectories(metaDir)
        Files.createDirectories(tmpDir)
    }

    fun validateCacheKey(key: String): String {
        if (!CACHE_KEY_REGEX.matches(key) || key.contains("..")) {
            throw InvalidIdentifierException("Invalid native Gradle cache key: '$key'")
        }
        return key
    }

    /**
     * Atomically stages opaque native Gradle cache bytes from a writer callback.
     * Enforces [maxEntrySizeBytes], computes SHA-256 while streaming, and evicts unpinned entries if over quota.
     */
    fun stageFromWriter(
        nativeKey: String,
        origin: CacheOrigin,
        invocationId: String,
        writer: (java.io.OutputStream) -> Unit
    ): StagedEntryMetadata? {
        validateCacheKey(nativeKey)
        Files.createDirectories(tmpDir)
        val tempPayload = Files.createTempFile(tmpDir, "stage-$nativeKey-", ".part")
        try {
            val md = MessageDigest.getInstance("SHA-256")
            var writtenBytes = 0L
            var exceededLimit = false

            Files.newOutputStream(tempPayload).use { rawOut ->
                val countingOut = object : java.io.OutputStream() {
                    override fun write(b: Int) {
                        writtenBytes++
                        if (writtenBytes > maxEntrySizeBytes) {
                            exceededLimit = true
                            throw EntryTooLargeException(writtenBytes, maxEntrySizeBytes)
                        }
                        md.update(b.toByte())
                        rawOut.write(b)
                    }

                    override fun write(b: ByteArray, off: Int, len: Int) {
                        writtenBytes += len
                        if (writtenBytes > maxEntrySizeBytes) {
                            exceededLimit = true
                            throw EntryTooLargeException(writtenBytes, maxEntrySizeBytes)
                        }
                        md.update(b, off, len)
                        rawOut.write(b, off, len)
                    }
                }
                try {
                    writer(countingOut)
                } catch (_: EntryTooLargeException) {
                    return null
                }
            }
            if (exceededLimit) return null

            val digest = Digests.SHA256_PREFIX + md.digest().joinToString("") { "%02x".format(it) }
            val targetPayload = payloadPath(nativeKey)
            val targetMeta = metaPath(nativeKey)
            Files.createDirectories(targetPayload.parent)
            Files.createDirectories(targetMeta.parent)

            moveAtomically(tempPayload, targetPayload)
            val meta = StagedEntryMetadata(
                nativeKey = nativeKey,
                payloadDigest = digest,
                sizeBytes = writtenBytes,
                origin = origin,
                invocationId = invocationId,
                storedAt = Instant.now().toString()
            )
            writeAtomically(targetMeta, CanonicalJson.encodeCanonical(StagedEntryMetadata.serializer(), meta))
            evictToQuota()
            return meta
        } finally {
            Files.deleteIfExists(tempPayload)
        }
    }

    /**
     * Reads and SHA-256 verifies a staged payload before exposing it to the consumer.
     * Throws [CorruptedBlobException] if bytes on disk do not match stored metadata.
     */
    fun readVerified(nativeKey: String): Pair<StagedEntryMetadata, ByteArray>? {
        validateCacheKey(nativeKey)
        val pPath = payloadPath(nativeKey)
        val mPath = metaPath(nativeKey)
        if (!Files.isRegularFile(pPath) || !Files.isRegularFile(mPath)) return null

        val meta = try {
            CanonicalJson.decodeVersioned(
                StagedEntryMetadata.serializer(),
                Files.readString(mPath, StandardCharsets.UTF_8),
                SchemaVersions.V1
            )
        } catch (e: Exception) {
            throw CorruptedBlobException("Corrupted staging metadata for key $nativeKey", e)
        }

        val bytes = Files.readAllBytes(pPath)
        val actualDigest = Digests.sha256(bytes)
        if (actualDigest != meta.payloadDigest || bytes.size.toLong() != meta.sizeBytes) {
            throw CorruptedBlobException(
                "Corrupted staged payload for key $nativeKey: expected ${meta.payloadDigest} (${meta.sizeBytes}B), got $actualDigest (${bytes.size}B)"
            )
        }
        return meta to bytes
    }

    fun openVerifiedStream(nativeKey: String): Pair<StagedEntryMetadata, InputStream>? {
        val (meta, bytes) = readVerified(nativeKey) ?: return null
        return meta to bytes.inputStream()
    }

    fun listEntries(): List<StagedEntryMetadata> {
        if (!Files.isDirectory(metaDir)) return emptyList()
        return Files.list(metaDir).use { stream ->
            stream
                .filter { it.fileName.toString().endsWith(".json") }
                .map { path ->
                    CanonicalJson.decodeVersioned(
                        StagedEntryMetadata.serializer(),
                        Files.readString(path, StandardCharsets.UTF_8),
                        SchemaVersions.V1
                    )
                }
                .toList()
                .sortedBy { it.storedAt }
        }
    }

    fun toCacheEntry(meta: StagedEntryMetadata): CacheEntry = CacheEntry(
        nativeKey = meta.nativeKey,
        payloadDigest = meta.payloadDigest,
        sizeBytes = meta.sizeBytes,
        origin = meta.origin,
        invocationId = meta.invocationId,
        stagingLocation = payloadPath(meta.nativeKey).toString()
    )

    @Synchronized
    fun pinCheckpointKeys(checkpointId: String, keys: Collection<String>) {
        keys.forEach { validateCacheKey(it) }
        val current = loadPins()
        val updated = current.pinnedByCheckpoint.toMutableMap()
        updated[checkpointId] = keys.distinct().sorted()
        savePins(PinnedKeysManifest(pinnedByCheckpoint = updated))
    }

    @Synchronized
    fun unpinCheckpoint(checkpointId: String) {
        val current = loadPins()
        if (!current.pinnedByCheckpoint.containsKey(checkpointId)) return
        val updated = current.pinnedByCheckpoint.toMutableMap()
        updated.remove(checkpointId)
        savePins(PinnedKeysManifest(pinnedByCheckpoint = updated))
    }

    fun pinnedKeys(): Set<String> =
        loadPins().pinnedByCheckpoint.values.flatten().toSet()

    @Synchronized
    fun evictToQuota(): Int {
        val all = listEntries()
        var total = all.sumOf { it.sizeBytes }
        if (total <= maxTotalBytes) return 0
        val pinned = pinnedKeys()
        var evicted = 0
        for (entry in all) {
            if (total <= maxTotalBytes) break
            if (entry.nativeKey in pinned) continue
            Files.deleteIfExists(payloadPath(entry.nativeKey))
            Files.deleteIfExists(metaPath(entry.nativeKey))
            total -= entry.sizeBytes
            evicted++
        }
        return evicted
    }

    fun payloadPath(nativeKey: String): Path {
        validateCacheKey(nativeKey)
        return entriesDir.resolve(nativeKey)
    }

    fun metaPath(nativeKey: String): Path {
        validateCacheKey(nativeKey)
        return metaDir.resolve("$nativeKey.json")
    }

    private fun loadPins(): PinnedKeysManifest {
        if (!Files.isRegularFile(pinsFile)) return PinnedKeysManifest()
        return CanonicalJson.decodeVersioned(
            PinnedKeysManifest.serializer(),
            Files.readString(pinsFile, StandardCharsets.UTF_8),
            SchemaVersions.V1
        )
    }

    private fun savePins(manifest: PinnedKeysManifest) {
        writeAtomically(pinsFile, CanonicalJson.encodeCanonical(PinnedKeysManifest.serializer(), manifest))
    }

    private fun moveAtomically(source: Path, target: Path) {
        try {
            Files.move(source, target, StandardCopyOption.ATOMIC_MOVE, StandardCopyOption.REPLACE_EXISTING)
        } catch (_: AtomicMoveNotSupportedException) {
            Files.move(source, target, StandardCopyOption.REPLACE_EXISTING)
        }
    }

    private fun writeAtomically(target: Path, content: String) {
        val temp = Files.createTempFile(target.parent, ".tmp-", ".part")
        try {
            Files.writeString(temp, content, StandardCharsets.UTF_8)
            moveAtomically(temp, target)
        } finally {
            Files.deleteIfExists(temp)
        }
    }

    private class EntryTooLargeException(actual: Long, limit: Long) :
        RuntimeException("Cache entry size $actual exceeds limit $limit")

    companion object {
        private val CACHE_KEY_REGEX = Regex("^[A-Za-z0-9._-]{8,128}$")
    }
}
