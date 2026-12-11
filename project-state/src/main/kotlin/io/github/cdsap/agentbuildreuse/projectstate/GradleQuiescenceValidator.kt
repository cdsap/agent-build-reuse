package io.github.cdsap.agentbuildreuse.projectstate

import java.nio.channels.FileChannel
import java.nio.channels.OverlappingFileLockException
import java.nio.file.Files
import java.nio.file.LinkOption
import java.nio.file.Path
import java.nio.file.StandardOpenOption
import java.util.concurrent.TimeUnit
import kotlin.io.path.isRegularFile

enum class QuiescenceStatus {
    QUIESCED,
    DAEMON_NOT_QUIESCED,
    INVALID_HISTORY_LOCK
}

data class QuiescenceCheckResult(
    val status: QuiescenceStatus,
    val checkedLocks: Int,
    val detail: String
) {
    val isQuiesced: Boolean get() = status == QuiescenceStatus.QUIESCED
}

/**
 * Validates that Gradle PersistentCache directories under `.gradle/` (or `<includedBuild>/.gradle/`)
 * are cleanly quiesced before capturing `INCREMENTAL_EXPERIMENTAL` history.
 *
 * ABR-02 proved that Gradle discards `executionHistory.bin` when its 17-byte `.lock` state header
 * is missing or captured while an active Gradle daemon still holds the lock.
 */
object GradleQuiescenceValidator {

    const val MIN_GRADLE_LOCK_HEADER_BYTES: Long = 17L

    fun validateHistoryRoot(historyRoot: Path): QuiescenceCheckResult {
        if (!Files.exists(historyRoot, LinkOption.NOFOLLOW_LINKS)) {
            return QuiescenceCheckResult(
                status = QuiescenceStatus.INVALID_HISTORY_LOCK,
                checkedLocks = 0,
                detail = "History root does not exist: $historyRoot"
            )
        }

        val lockFiles = mutableListOf<Path>()
        var hasPersistentBinFiles = false

        Files.walk(historyRoot).use { stream ->
            stream.forEach { p ->
                if (p.isRegularFile(LinkOption.NOFOLLOW_LINKS)) {
                    val name = p.fileName.toString()
                    if (name.endsWith(".lock")) {
                        lockFiles.add(p)
                    } else if (name.endsWith(".bin")) {
                        hasPersistentBinFiles = true
                    }
                }
            }
        }

        if (hasPersistentBinFiles && lockFiles.isEmpty()) {
            return QuiescenceCheckResult(
                status = QuiescenceStatus.INVALID_HISTORY_LOCK,
                checkedLocks = 0,
                detail = "PersistentCache .bin files exist under $historyRoot without required .lock headers"
            )
        }

        for (lockFile in lockFiles.sorted()) {
            val size = Files.size(lockFile)
            if (size < MIN_GRADLE_LOCK_HEADER_BYTES) {
                return QuiescenceCheckResult(
                    status = QuiescenceStatus.INVALID_HISTORY_LOCK,
                    checkedLocks = lockFiles.size,
                    detail = "Lock header too small (${size}B < ${MIN_GRADLE_LOCK_HEADER_BYTES}B): ${lockFile.fileName}"
                )
            }
            val lockCheck = probeExclusiveLock(lockFile)
            if (!lockCheck) {
                return QuiescenceCheckResult(
                    status = QuiescenceStatus.DAEMON_NOT_QUIESCED,
                    checkedLocks = lockFiles.size,
                    detail = "Active OS lock held on ${lockFile.fileName}; stop Gradle daemon (--stop) before capture"
                )
            }
        }

        return QuiescenceCheckResult(
            status = QuiescenceStatus.QUIESCED,
            checkedLocks = lockFiles.size,
            detail = "All ${lockFiles.size} lock header(s) verified quiesced"
        )
    }

    /**
     * Stops active Gradle daemons for [workspaceDir] using `./gradlew --stop` so PersistentCache
     * locks flush cleanly before capturing `.gradle` execution history.
     */
    fun quiesceGradleDaemons(workspaceDir: Path, timeoutSeconds: Long = 30L): Boolean {
        val isWindows = System.getProperty("os.name", "").lowercase().contains("win")
        val wrapper = workspaceDir.resolve(if (isWindows) "gradlew.bat" else "gradlew")
        if (!Files.isRegularFile(wrapper)) {
            return false
        }
        val cmd = if (isWindows) listOf("cmd", "/c", wrapper.toString(), "--stop") else listOf(wrapper.toString(), "--stop")
        val process = ProcessBuilder(cmd)
            .directory(workspaceDir.toFile())
            .redirectErrorStream(true)
            .start()
        val finished = process.waitFor(timeoutSeconds, TimeUnit.SECONDS)
        if (!finished) {
            process.destroyForcibly()
            return false
        }
        return process.exitValue() == 0
    }

    private fun probeExclusiveLock(lockFile: Path): Boolean {
        return try {
            FileChannel.open(lockFile, StandardOpenOption.READ, StandardOpenOption.WRITE).use { ch ->
                val lock = try {
                    ch.tryLock()
                } catch (_: OverlappingFileLockException) {
                    null
                }
                if (lock == null) {
                    false
                } else {
                    lock.release()
                    true
                }
            }
        } catch (_: Exception) {
            false
        }
    }
}
