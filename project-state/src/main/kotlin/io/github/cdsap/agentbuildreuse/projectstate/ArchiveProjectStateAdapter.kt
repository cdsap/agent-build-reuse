package io.github.cdsap.agentbuildreuse.projectstate

import io.github.cdsap.agentbuildreuse.core.digest.Digests
import io.github.cdsap.agentbuildreuse.core.model.CompatibilityRequirements
import io.github.cdsap.agentbuildreuse.core.model.StateArtifact
import io.github.cdsap.agentbuildreuse.core.model.StateArtifactKind
import io.github.cdsap.agentbuildreuse.core.storage.BlobStore
import io.github.cdsap.agentbuildreuse.core.validation.CorruptedBlobException
import io.github.cdsap.agentbuildreuse.core.validation.Identifiers
import java.io.ByteArrayInputStream
import java.io.ByteArrayOutputStream
import java.nio.file.Files
import java.nio.file.LinkOption
import java.nio.file.Path
import java.util.zip.ZipEntry
import java.util.zip.ZipInputStream
import java.util.zip.ZipOutputStream
import kotlin.io.path.isDirectory
import kotlin.io.path.isRegularFile
import kotlin.io.path.isSymbolicLink
import kotlin.io.path.relativeTo

data class CaptureReport(
    val artifacts: List<StateArtifact>,
    val durationMs: Long,
    val totalFiles: Int,
    val totalUncompressedBytes: Long,
    val totalCompressedBytes: Long,
    val skippedPaths: Map<String, String> = emptyMap()
)

data class RestoreReport(
    val outcome: RestoreOutcome,
    val durationMs: Long,
    val restoredFiles: Int,
    val restoredBytes: Long
)

data class RestoreLimits(
    val maxUncompressedBytesPerArtifact: Long = 512L * 1024L * 1024L,
    val maxEntriesPerArtifact: Int = 100_000
)

/**
 * Captures and restores explicitly allowlisted project outputs and (opt-in) ABR-02-validated
 * incremental execution history using content-addressed zip archives stored in [BlobStore].
 */
class ArchiveProjectStateAdapter(
    private val blobStore: BlobStore,
    private val limits: RestoreLimits = RestoreLimits()
) : ProjectStateCaptureAdapter, ProjectStateRestoreAdapter {

    override fun capture(request: CaptureRequest): List<StateArtifact> =
        captureWithReport(request).artifacts

    fun captureWithReport(request: CaptureRequest): CaptureReport {
        val t0 = System.nanoTime()
        val workspaceRoot = request.workspaceDir.toAbsolutePath().normalize()
        val artifacts = mutableListOf<StateArtifact>()
        val skipped = linkedMapOf<String, String>()
        var totalFiles = 0
        var totalUncompressed = 0L
        var totalCompressed = 0L

        val workspacePathDigest = Digests.sha256(workspaceRoot.toString())

        for (rawLogical in request.allowedLogicalPaths.distinct().sorted()) {
            val logicalPath = Identifiers.requireValidLogicalPath(rawLogical)
            if (isForbiddenRoot(logicalPath, request.profile)) {
                skipped[logicalPath] = "FORBIDDEN_ROOT_FOR_PROFILE"
                continue
            }
            val targetPath = workspaceRoot.resolve(logicalPath).normalize()
            if (!targetPath.startsWith(workspaceRoot)) {
                skipped[logicalPath] = "ESCAPES_WORKSPACE"
                continue
            }
            if (!Files.exists(targetPath, LinkOption.NOFOLLOW_LINKS)) {
                skipped[logicalPath] = "NOT_FOUND"
                continue
            }
            if (targetPath.isSymbolicLink()) {
                skipped[logicalPath] = "SYMLINK_REJECTED"
                continue
            }

            val isHistoryRoot = isGradleHistoryPath(logicalPath)
            if (isHistoryRoot && request.profile != ProjectStateProfile.INCREMENTAL_EXPERIMENTAL) {
                skipped[logicalPath] = "HISTORY_REQUIRES_INCREMENTAL_EXPERIMENTAL_PROFILE"
                continue
            }
            if (isHistoryRoot && request.requireQuiescedHistory) {
                val quiescence = GradleQuiescenceValidator.validateHistoryRoot(targetPath)
                if (!quiescence.isQuiesced) {
                    skipped[logicalPath] = "${quiescence.status.name}: ${quiescence.detail}"
                    continue
                }
            }

            val excludeKotlinIc = request.profile == ProjectStateProfile.OUTPUTS_ONLY &&
                !request.includeKotlinIncrementalCachesInOutputsOnly
            if (excludeKotlinIc && isKotlinIncrementalCachePath(logicalPath)) {
                skipped[logicalPath] = "KOTLIN_IC_EXCLUDED_IN_OUTPUTS_ONLY"
                continue
            }

            val (zipBytes, fileCount, uncompressedBytes) = packPathToZip(
                workspaceRoot = workspaceRoot,
                targetPath = targetPath,
                isHistoryRoot = isHistoryRoot,
                excludeKotlinIc = excludeKotlinIc
            )
            val blobRef = blobStore.put(zipBytes)

            val kind = when {
                isHistoryRoot -> StateArtifactKind.INCREMENTAL_HISTORY_ARCHIVE
                logicalPath.contains("local-state") -> StateArtifactKind.LOCAL_STATE_ARCHIVE
                else -> StateArtifactKind.OUTPUT_ARCHIVE
            }
            val compatibility = if (isHistoryRoot) {
                request.compatibility.copy(
                    requiresSameWorkspacePath = true,
                    workspacePathDigest = workspacePathDigest
                )
            } else {
                request.compatibility
            }

            artifacts += StateArtifact(
                kind = kind,
                profile = request.profile.id,
                logicalPath = logicalPath,
                blobDigest = blobRef.digest,
                sizeBytes = blobRef.sizeBytes,
                compatibility = compatibility
            )
            totalFiles += fileCount
            totalUncompressed += uncompressedBytes
            totalCompressed += blobRef.sizeBytes
        }

        val durationMs = (System.nanoTime() - t0) / 1_000_000L
        return CaptureReport(
            artifacts = artifacts,
            durationMs = durationMs,
            totalFiles = totalFiles,
            totalUncompressedBytes = totalUncompressed,
            totalCompressedBytes = totalCompressed,
            skippedPaths = skipped
        )
    }

    override fun restore(request: RestoreRequest): RestoreOutcome =
        restoreWithReport(request).outcome

    fun restoreWithReport(request: RestoreRequest): RestoreReport {
        val t0 = System.nanoTime()
        val workspaceRoot = request.workspaceDir.toAbsolutePath().normalize()
        val currentWorkspaceDigest = Digests.sha256(workspaceRoot.toString())
        val restored = mutableListOf<StateArtifact>()
        val declined = linkedMapOf<String, String>()
        var totalFiles = 0
        var totalBytes = 0L

        for (artifact in request.artifacts) {
            val logicalPath = try {
                Identifiers.requireValidLogicalPath(artifact.logicalPath)
            } catch (e: Exception) {
                declined[artifact.logicalPath] = "INVALID_LOGICAL_PATH: ${e.message}"
                continue
            }

            if (isProtectedSourceRoot(logicalPath)) {
                declined[logicalPath] = "COLLIDES_WITH_PROTECTED_SOURCE_ROOT"
                continue
            }

            val compatFailure = checkCompatibility(
                artifact = artifact,
                current = request.currentCompatibility,
                currentWorkspaceDigest = currentWorkspaceDigest,
                allowExperimentalHistory = request.allowExperimentalHistory
            )
            if (compatFailure != null) {
                declined[logicalPath] = compatFailure
                continue
            }

            val archiveBytes = try {
                blobStore.get(artifact.blobDigest)
            } catch (e: CorruptedBlobException) {
                declined[logicalPath] = "CORRUPTED_BLOB: ${e.message}"
                continue
            } catch (e: Exception) {
                declined[logicalPath] = "BLOB_READ_ERROR: ${e.message}"
                continue
            }
            if (archiveBytes == null) {
                declined[logicalPath] = "BLOB_MISSING"
                continue
            }

            when (val extractResult = extractAndInstallTransactionally(workspaceRoot, logicalPath, archiveBytes)) {
                is ExtractOutcome.Success -> {
                    restored += artifact
                    totalFiles += extractResult.files
                    totalBytes += extractResult.bytes
                }
                is ExtractOutcome.Rejected -> {
                    declined[logicalPath] = extractResult.reason
                }
            }
        }

        val durationMs = (System.nanoTime() - t0) / 1_000_000L
        return RestoreReport(
            outcome = RestoreOutcome(restoredArtifacts = restored, declinedReasons = declined),
            durationMs = durationMs,
            restoredFiles = totalFiles,
            restoredBytes = totalBytes
        )
    }

    fun checkCompatibility(
        artifact: StateArtifact,
        current: CompatibilityRequirements,
        currentWorkspaceDigest: String,
        allowExperimentalHistory: Boolean
    ): String? {
        val req = artifact.compatibility
        val isHistory = artifact.kind == StateArtifactKind.INCREMENTAL_HISTORY_ARCHIVE ||
            artifact.profile == ProjectStateProfile.INCREMENTAL_EXPERIMENTAL.id

        if (isHistory && !allowExperimentalHistory) {
            return "EXPERIMENTAL_HISTORY_NOT_ENABLED"
        }
        if (req.gradleVersion != current.gradleVersion) {
            return "INCOMPATIBLE_GRADLE_VERSION: expected=${req.gradleVersion} actual=${current.gradleVersion}"
        }
        if (req.javaMajorVersion != current.javaMajorVersion) {
            return "INCOMPATIBLE_JAVA_VERSION: expected=${req.javaMajorVersion} actual=${current.javaMajorVersion}"
        }
        if (req.osFamily != current.osFamily || req.osArch != current.osArch) {
            return "INCOMPATIBLE_OS_ARCH: expected=${req.osFamily}/${req.osArch} actual=${current.osFamily}/${current.osArch}"
        }
        if (req.extraEnvironmentDigest != null && req.extraEnvironmentDigest != current.extraEnvironmentDigest) {
            return "INCOMPATIBLE_ENVIRONMENT_DIGEST"
        }
        if (isHistory) {
            if (req.javaVendor != current.javaVendor) {
                return "INCOMPATIBLE_JAVA_VENDOR: expected=${req.javaVendor} actual=${current.javaVendor}"
            }
            if (req.pluginVersions != current.pluginVersions) {
                return "INCOMPATIBLE_PLUGIN_VERSIONS"
            }
            if (req.requiresSameWorkspacePath && req.workspacePathDigest != currentWorkspaceDigest) {
                return "INCOMPATIBLE_WORKSPACE_PATH"
            }
        }
        return null
    }

    private fun packPathToZip(
        workspaceRoot: Path,
        targetPath: Path,
        isHistoryRoot: Boolean,
        excludeKotlinIc: Boolean = false
    ): Triple<ByteArray, Int, Long> {
        val baos = ByteArrayOutputStream()
        var files = 0
        var uncompressed = 0L

        ZipOutputStream(baos).use { zos ->
            val paths = if (targetPath.isDirectory(LinkOption.NOFOLLOW_LINKS)) {
                Files.walk(targetPath).use { stream ->
                    stream.sorted().toList()
                }
            } else {
                listOf(targetPath)
            }

            for (path in paths) {
                if (path.isSymbolicLink()) continue
                val rel = path.relativeTo(workspaceRoot).toString().replace('\\', '/')
                if (isExcludedFile(rel, isHistoryRoot, excludeKotlinIc)) continue

                if (path.isDirectory(LinkOption.NOFOLLOW_LINKS)) {
                    val dirEntry = ZipEntry("$rel/").apply { time = 0L }
                    zos.putNextEntry(dirEntry)
                    zos.closeEntry()
                } else if (path.isRegularFile(LinkOption.NOFOLLOW_LINKS)) {
                    val bytes = Files.readAllBytes(path)
                    val fileEntry = ZipEntry(rel).apply { time = 0L }
                    zos.putNextEntry(fileEntry)
                    zos.write(bytes)
                    zos.closeEntry()
                    files++
                    uncompressed += bytes.size
                }
            }
        }
        return Triple(baos.toByteArray(), files, uncompressed)
    }

    private sealed class ExtractOutcome {
        data class Success(val files: Int, val bytes: Long) : ExtractOutcome()
        data class Rejected(val reason: String) : ExtractOutcome()
    }

    private fun extractAndInstallTransactionally(
        workspaceRoot: Path,
        ownedLogicalRoot: String,
        zipBytes: ByteArray
    ): ExtractOutcome {
        val stagingRoot = Files.createTempDirectory("abr-state-restore-")
        val backupDir = Files.createTempDirectory("abr-state-backup-")
        val ownedTarget = workspaceRoot.resolve(ownedLogicalRoot).normalize()
        if (!ownedTarget.startsWith(workspaceRoot)) {
            stagingRoot.toFile().deleteRecursively()
            backupDir.toFile().deleteRecursively()
            return ExtractOutcome.Rejected("OWNED_ROOT_ESCAPES_WORKSPACE")
        }

        var entryCount = 0
        var fileCount = 0
        var totalUncompressed = 0L

        try {
            // Phase 1: Validate and extract entirely into isolated stagingRoot
            ZipInputStream(ByteArrayInputStream(zipBytes)).use { zis ->
                while (true) {
                    val entry = zis.nextEntry ?: break
                    entryCount++
                    if (entryCount > limits.maxEntriesPerArtifact) {
                        return ExtractOutcome.Rejected("ARCHIVE_ENTRY_LIMIT_EXCEEDED")
                    }
                    val rawName = entry.name
                    if (rawName.startsWith("/") || rawName.contains('\\') || rawName.contains('\u0000')) {
                        return ExtractOutcome.Rejected("UNSAFE_ARCHIVE_PATH: $rawName")
                    }
                    val cleanName = rawName.trimEnd('/')
                    if (cleanName.isEmpty()) continue
                    try {
                        Identifiers.requireValidLogicalPath(cleanName)
                    } catch (_: Exception) {
                        return ExtractOutcome.Rejected("PATH_TRAVERSAL: $rawName")
                    }
                    if (isProtectedSourceRoot(cleanName)) {
                        return ExtractOutcome.Rejected("PROTECTED_SOURCE_COLLISION: $cleanName")
                    }
                    // Every entry MUST fall inside the explicitly owned logical root
                    if (cleanName != ownedLogicalRoot && !cleanName.startsWith("$ownedLogicalRoot/")) {
                        return ExtractOutcome.Rejected("OUTSIDE_OWNED_ROOT: $cleanName not under $ownedLogicalRoot")
                    }

                    val stagedDest = stagingRoot.resolve(cleanName).normalize()
                    if (!stagedDest.startsWith(stagingRoot)) {
                        return ExtractOutcome.Rejected("STAGING_ESCAPE: $rawName")
                    }

                    if (entry.isDirectory || rawName.endsWith("/")) {
                        Files.createDirectories(stagedDest)
                    } else {
                        Files.createDirectories(stagedDest.parent)
                        val buffer = ByteArray(16 * 1024)
                        Files.newOutputStream(stagedDest).use { out ->
                            while (true) {
                                val read = zis.read(buffer)
                                if (read <= 0) break
                                totalUncompressed += read
                                if (totalUncompressed > limits.maxUncompressedBytesPerArtifact) {
                                    return ExtractOutcome.Rejected("SIZE_BOMB_LIMIT_EXCEEDED")
                                }
                                out.write(buffer, 0, read)
                            }
                        }
                        fileCount++
                    }
                    zis.closeEntry()
                }
            }

            // Phase 2: Transactional swap with rollback backup
            val stagedOwned = stagingRoot.resolve(ownedLogicalRoot)
            val backupOwned = backupDir.resolve("previous")
            val hadExisting = Files.exists(ownedTarget, LinkOption.NOFOLLOW_LINKS)

            if (hadExisting) {
                Files.move(ownedTarget, backupOwned)
            }
            try {
                if (Files.exists(stagedOwned)) {
                    Files.createDirectories(ownedTarget.parent)
                    Files.move(stagedOwned, ownedTarget)
                }
            } catch (e: Exception) {
                // Rollback to previous state on installation failure
                ownedTarget.toFile().deleteRecursively()
                if (hadExisting && Files.exists(backupOwned)) {
                    Files.move(backupOwned, ownedTarget)
                }
                return ExtractOutcome.Rejected("INSTALL_FAILED_ROLLED_BACK: ${e.message}")
            }

            return ExtractOutcome.Success(fileCount, totalUncompressed)
        } catch (e: Exception) {
            return ExtractOutcome.Rejected("ARCHIVE_CORRUPT: ${e.message}")
        } finally {
            stagingRoot.toFile().deleteRecursively()
            backupDir.toFile().deleteRecursively()
        }
    }

    private fun isGradleHistoryPath(logicalPath: String): Boolean {
        val segments = logicalPath.split('/')
        return segments.any { it == ".gradle" }
    }

    private fun isForbiddenRoot(logicalPath: String, profile: ProjectStateProfile): Boolean {
        if (isProtectedSourceRoot(logicalPath)) return true
        if (logicalPath.contains(".gradle/configuration-cache")) return true
        if (logicalPath.startsWith(".agent-build-reuse")) return true
        if (profile == ProjectStateProfile.OUTPUTS_ONLY && isGradleHistoryPath(logicalPath)) {
            return true
        }
        return false
    }

    private fun isProtectedSourceRoot(logicalPath: String): Boolean {
        val first = logicalPath.substringBefore('/')
        if (first in PROTECTED_TOP_LEVEL) return true
        if (logicalPath.endsWith(".gradle") || logicalPath.endsWith(".gradle.kts")) return true
        if (logicalPath.contains("/src/") || logicalPath.endsWith("/src")) return true
        if (logicalPath.endsWith(".pem") || logicalPath.endsWith(".key") || logicalPath.endsWith(".env")) return true
        return false
    }

    private fun isKotlinIncrementalCachePath(relativePath: String): Boolean {
        return relativePath == "build/kotlin" ||
            relativePath.startsWith("build/kotlin/") ||
            relativePath.endsWith("/build/kotlin") ||
            relativePath.contains("/build/kotlin/")
    }

    private fun isExcludedFile(
        relativePath: String,
        isHistoryRoot: Boolean,
        excludeKotlinIc: Boolean = false
    ): Boolean {
        val fileName = relativePath.substringAfterLast('/')
        if (fileName == "gc.properties" || fileName == "credentials.json") return true
        if (fileName.endsWith(".pem") || fileName.endsWith(".key") || fileName.startsWith(".env")) return true
        if (relativePath.contains(".gradle/configuration-cache")) return true
        if (excludeKotlinIc && !isHistoryRoot && isKotlinIncrementalCachePath(relativePath)) return true
        if (!isHistoryRoot && fileName.endsWith(".lock")) return true
        return false
    }

    companion object {
        private val PROTECTED_TOP_LEVEL = setOf(
            ".git",
            "src",
            "gradle",
            "gradlew",
            "gradlew.bat",
            "settings.gradle",
            "settings.gradle.kts",
            "build.gradle",
            "build.gradle.kts",
            "gradle.properties"
        )
    }
}
