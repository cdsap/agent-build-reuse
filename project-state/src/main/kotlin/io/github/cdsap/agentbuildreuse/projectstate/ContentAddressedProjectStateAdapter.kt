package io.github.cdsap.agentbuildreuse.projectstate

import io.github.cdsap.agentbuildreuse.core.digest.Digests
import io.github.cdsap.agentbuildreuse.core.json.CanonicalJson
import io.github.cdsap.agentbuildreuse.core.model.SchemaVersions
import io.github.cdsap.agentbuildreuse.core.storage.BatchBlobPresenceStore
import io.github.cdsap.agentbuildreuse.core.storage.BlobStore
import io.github.cdsap.agentbuildreuse.core.validation.Identifiers
import kotlinx.serialization.Serializable
import java.nio.charset.StandardCharsets
import java.nio.file.Files
import java.nio.file.LinkOption
import java.nio.file.Path
import kotlin.io.path.isDirectory
import kotlin.io.path.isRegularFile
import kotlin.io.path.isSymbolicLink
import kotlin.io.path.relativeTo

@Serializable
data class CasFileEntry(
    val relativePath: String,
    val blobDigest: String,
    val sizeBytes: Long
)

@Serializable
data class CasTreeManifest(
    val schemaVersion: Int = SchemaVersions.V1,
    val logicalRoot: String,
    val files: List<CasFileEntry>,
    val emptyDirectories: List<String> = emptyList()
)

data class CasCaptureMetrics(
    val manifest: CasTreeManifest,
    val manifestDigest: String,
    val totalFiles: Int,
    val totalUncompressedBytes: Long,
    val newlyUploadedObjects: Int,
    val newlyUploadedBytes: Long,
    val deduplicatedObjects: Int,
    val deduplicatedBytes: Long
) {
    val dedupRatio: Double
        get() = if (totalUncompressedBytes == 0L) 0.0 else deduplicatedBytes.toDouble() / totalUncompressedBytes.toDouble()
}

/**
 * ABR-11 content-addressed per-file deduplicating project-state prototype.
 * Stores each file individually in [BlobStore] by SHA-256 digest so unchanged files across
 * agent iterations require zero re-upload bytes.
 */
class ContentAddressedProjectStateAdapter(
    private val blobStore: BlobStore
) {
    fun captureDirectory(workspaceDir: Path, logicalRoot: String): CasCaptureMetrics {
        val validRoot = Identifiers.requireValidLogicalPath(logicalRoot)
        val ws = workspaceDir.toAbsolutePath().normalize()
        val target = ws.resolve(validRoot).normalize()
        require(target.startsWith(ws)) { "Path escapes workspace: $logicalRoot" }

        val entries = mutableListOf<CasFileEntry>()
        val emptyDirs = mutableListOf<String>()
        var totalBytes = 0L
        var newObjects = 0
        var newBytes = 0L
        var dedupObjects = 0
        var dedupBytes = 0L

        if (Files.exists(target, LinkOption.NOFOLLOW_LINKS)) {
            val allPaths = Files.walk(target).use { s -> s.sorted().toList() }
            val pendingFiles = mutableListOf<Triple<String, String, ByteArray>>()
            for (path in allPaths) {
                if (path.isSymbolicLink()) continue
                val rel = path.relativeTo(ws).toString().replace('\\', '/')
                if (path.isDirectory(LinkOption.NOFOLLOW_LINKS)) {
                    val isEmpty = Files.list(path).use { it.findAny().isEmpty }
                    if (isEmpty) emptyDirs += rel
                } else if (path.isRegularFile(LinkOption.NOFOLLOW_LINKS)) {
                    val bytes = Files.readAllBytes(path)
                    val digest = Digests.sha256(bytes)
                    pendingFiles += Triple(rel, digest, bytes)
                }
            }

            // Use single-round-trip batched missing query when backed by BatchBlobPresenceStore (ABR-17)
            val missingDigests: Set<String>? = if (blobStore is BatchBlobPresenceStore && pendingFiles.isNotEmpty()) {
                blobStore.findMissing(pendingFiles.map { it.second })
            } else {
                null
            }
            val uploadedInBatch = mutableSetOf<String>()

            for ((rel, digest, bytes) in pendingFiles) {
                val alreadyExists = if (missingDigests != null) {
                    digest !in missingDigests || digest in uploadedInBatch
                } else {
                    blobStore.exists(digest)
                }
                if (alreadyExists) {
                    dedupObjects++
                    dedupBytes += bytes.size
                } else {
                    blobStore.put(bytes)
                    uploadedInBatch += digest
                    newObjects++
                    newBytes += bytes.size
                }
                totalBytes += bytes.size
                entries += CasFileEntry(rel, digest, bytes.size.toLong())
            }
        }

        val manifest = CasTreeManifest(
            logicalRoot = validRoot,
            files = entries.sortedBy { it.relativePath },
            emptyDirectories = emptyDirs.sorted()
        )
        val manifestBytes = CanonicalJson.encodeCanonical(CasTreeManifest.serializer(), manifest)
            .toByteArray(StandardCharsets.UTF_8)
        val manifestRef = blobStore.put(manifestBytes)

        return CasCaptureMetrics(
            manifest = manifest,
            manifestDigest = manifestRef.digest,
            totalFiles = entries.size,
            totalUncompressedBytes = totalBytes,
            newlyUploadedObjects = newObjects,
            newlyUploadedBytes = newBytes,
            deduplicatedObjects = dedupObjects,
            deduplicatedBytes = dedupBytes
        )
    }

    fun restoreDirectory(workspaceDir: Path, manifestDigest: String): Int {
        val manifestBytes = blobStore.get(manifestDigest)
            ?: throw IllegalStateException("CAS tree manifest missing: $manifestDigest")
        val manifest = CanonicalJson.decodeVersioned(
            CasTreeManifest.serializer(),
            String(manifestBytes, StandardCharsets.UTF_8),
            SchemaVersions.V1
        )
        val ws = workspaceDir.toAbsolutePath().normalize()
        val ownedRoot = Identifiers.requireValidLogicalPath(manifest.logicalRoot)
        val staging = Files.createTempDirectory("abr-cas-restore-")
        val backup = Files.createTempDirectory("abr-cas-backup-")
        val ownedTarget = ws.resolve(ownedRoot).normalize()

        try {
            for (dir in manifest.emptyDirectories) {
                val valid = Identifiers.requireValidLogicalPath(dir)
                require(valid == ownedRoot || valid.startsWith("$ownedRoot/"))
                Files.createDirectories(staging.resolve(valid))
            }
            for (entry in manifest.files) {
                val valid = Identifiers.requireValidLogicalPath(entry.relativePath)
                require(valid == ownedRoot || valid.startsWith("$ownedRoot/"))
                val bytes = blobStore.get(entry.blobDigest)
                    ?: throw IllegalStateException("Missing CAS file blob ${entry.blobDigest} for $valid")
                val dest = staging.resolve(valid)
                Files.createDirectories(dest.parent)
                Files.write(dest, bytes)
            }
            val hadExisting = Files.exists(ownedTarget, LinkOption.NOFOLLOW_LINKS)
            if (hadExisting) Files.move(ownedTarget, backup.resolve("prev"))
            try {
                val stagedOwned = staging.resolve(ownedRoot)
                if (Files.exists(stagedOwned)) {
                    Files.createDirectories(ownedTarget.parent)
                    Files.move(stagedOwned, ownedTarget)
                }
            } catch (e: Exception) {
                ownedTarget.toFile().deleteRecursively()
                if (hadExisting) Files.move(backup.resolve("prev"), ownedTarget)
                throw e
            }
            return manifest.files.size
        } finally {
            staging.toFile().deleteRecursively()
            backup.toFile().deleteRecursively()
        }
    }
}

enum class RestoreRecommendation {
    RESTORE_FULL_PROFILE,
    SKIP_RESTORE_USE_NORMAL_BUILD
}

data class CostBenefitEstimate(
    val recommendation: RestoreRecommendation,
    val estimatedTransferMs: Long,
    val estimatedTotalRestoreMs: Long,
    val criticalPathSavingsMs: Long,
    val netGainMs: Long,
    val reason: String
)

/**
 * Estimates whether restoring a project-state profile yields a real wall-clock win on the critical path
 * (not naive serial task time sums), factoring transfer throughput, verification/unpack cost, and coherence.
 */
object SelectiveRestoreEstimator {
    fun evaluate(
        transferBytes: Long,
        effectiveThroughputBytesPerSec: Long,
        verifyAndUnpackMs: Long,
        measuredCriticalPathAvoidedMs: Long,
        dependencyClosureCoherent: Boolean,
        minNetGainMs: Long = 500L
    ): CostBenefitEstimate {
        if (!dependencyClosureCoherent) {
            return CostBenefitEstimate(
                recommendation = RestoreRecommendation.SKIP_RESTORE_USE_NORMAL_BUILD,
                estimatedTransferMs = 0L,
                estimatedTotalRestoreMs = 0L,
                criticalPathSavingsMs = measuredCriticalPathAvoidedMs,
                netGainMs = -verifyAndUnpackMs,
                reason = "INCOHERENT_DEPENDENCY_CLOSURE"
            )
        }
        val safeThroughput = effectiveThroughputBytesPerSec.coerceAtLeast(1L)
        val transferMs = (transferBytes * 1000L) / safeThroughput
        val totalRestoreMs = transferMs + verifyAndUnpackMs
        val netGain = measuredCriticalPathAvoidedMs - totalRestoreMs
        return if (netGain >= minNetGainMs) {
            CostBenefitEstimate(
                recommendation = RestoreRecommendation.RESTORE_FULL_PROFILE,
                estimatedTransferMs = transferMs,
                estimatedTotalRestoreMs = totalRestoreMs,
                criticalPathSavingsMs = measuredCriticalPathAvoidedMs,
                netGainMs = netGain,
                reason = "NET_CRITICAL_PATH_GAIN_${netGain}MS"
            )
        } else {
            CostBenefitEstimate(
                recommendation = RestoreRecommendation.SKIP_RESTORE_USE_NORMAL_BUILD,
                estimatedTransferMs = transferMs,
                estimatedTotalRestoreMs = totalRestoreMs,
                criticalPathSavingsMs = measuredCriticalPathAvoidedMs,
                netGainMs = netGain,
                reason = "RESTORE_OVERHEAD_EXCEEDS_THRESHOLD"
            )
        }
    }
}
