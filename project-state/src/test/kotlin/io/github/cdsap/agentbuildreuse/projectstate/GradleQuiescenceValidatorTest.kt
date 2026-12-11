package io.github.cdsap.agentbuildreuse.projectstate

import io.github.cdsap.agentbuildreuse.core.model.CompatibilityRequirements
import io.github.cdsap.agentbuildreuse.core.storage.LocalFileStore
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertFalse
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test
import org.junit.jupiter.api.io.TempDir
import java.nio.channels.FileChannel
import java.nio.file.Files
import java.nio.file.Path
import java.nio.file.StandardOpenOption

class GradleQuiescenceValidatorTest {

    private fun baseCompat() = CompatibilityRequirements(
        gradleVersion = "9.7.1",
        javaMajorVersion = "21",
        javaVendor = "Eclipse Adoptium",
        osFamily = "linux",
        osArch = "amd64"
    )

    @Test
    fun `rejects history capture when active OS lock is held by a running Gradle daemon`(@TempDir temp: Path) {
        val store = LocalFileStore(temp.resolve("store"))
        val adapter = ArchiveProjectStateAdapter(store)
        val ws = temp.resolve("ws")
        val histDir = ws.resolve(".gradle/9.7.1/executionHistory")
        Files.createDirectories(histDir)
        Files.writeString(histDir.resolve("executionHistory.bin"), "hist-bytes")
        val lockFile = histDir.resolve("executionHistory.lock")
        Files.write(lockFile, ByteArray(17) { 1 })

        FileChannel.open(lockFile, StandardOpenOption.READ, StandardOpenOption.WRITE).use { ch ->
            ch.lock().use {
                val check = GradleQuiescenceValidator.validateHistoryRoot(histDir)
                assertEquals(QuiescenceStatus.DAEMON_NOT_QUIESCED, check.status)
                assertFalse(check.isQuiesced)

                val capture = adapter.captureWithReport(
                    CaptureRequest(
                        workspaceDir = ws,
                        profile = ProjectStateProfile.INCREMENTAL_EXPERIMENTAL,
                        compatibility = baseCompat(),
                        allowedLogicalPaths = listOf(".gradle/9.7.1/executionHistory")
                    )
                )
                assertTrue(capture.artifacts.isEmpty())
                val skipReason = capture.skippedPaths[".gradle/9.7.1/executionHistory"]!!
                assertTrue(skipReason.startsWith("DAEMON_NOT_QUIESCED"), "Unexpected skip reason: $skipReason")
            }
        }

        // Once lock is released (daemon quiesced), capture succeeds
        val quiescedCapture = adapter.captureWithReport(
            CaptureRequest(
                workspaceDir = ws,
                profile = ProjectStateProfile.INCREMENTAL_EXPERIMENTAL,
                compatibility = baseCompat(),
                allowedLogicalPaths = listOf(".gradle/9.7.1/executionHistory")
            )
        )
        assertEquals(1, quiescedCapture.artifacts.size)
        assertTrue(quiescedCapture.skippedPaths.isEmpty())
    }

    @Test
    fun `rejects history root with missing or truncated PersistentCache lock header`(@TempDir temp: Path) {
        val store = LocalFileStore(temp.resolve("store"))
        val adapter = ArchiveProjectStateAdapter(store)
        val ws = temp.resolve("ws")

        // 1. .bin present without .lock header
        val missingLockDir = ws.resolve(".gradle/9.7.1/executionHistory")
        Files.createDirectories(missingLockDir)
        Files.writeString(missingLockDir.resolve("executionHistory.bin"), "hist-bytes")

        val resMissing = adapter.captureWithReport(
            CaptureRequest(
                workspaceDir = ws,
                profile = ProjectStateProfile.INCREMENTAL_EXPERIMENTAL,
                compatibility = baseCompat(),
                allowedLogicalPaths = listOf(".gradle/9.7.1/executionHistory")
            )
        )
        assertTrue(resMissing.artifacts.isEmpty())
        assertTrue(resMissing.skippedPaths[".gradle/9.7.1/executionHistory"]!!.startsWith("INVALID_HISTORY_LOCK"))

        // 2. Truncated (<17B) .lock header
        Files.write(missingLockDir.resolve("executionHistory.lock"), ByteArray(4))
        val resTruncated = adapter.captureWithReport(
            CaptureRequest(
                workspaceDir = ws,
                profile = ProjectStateProfile.INCREMENTAL_EXPERIMENTAL,
                compatibility = baseCompat(),
                allowedLogicalPaths = listOf(".gradle/9.7.1/executionHistory")
            )
        )
        assertTrue(resTruncated.artifacts.isEmpty())
        assertTrue(resTruncated.skippedPaths[".gradle/9.7.1/executionHistory"]!!.startsWith("INVALID_HISTORY_LOCK"))
    }

    @Test
    fun `recognizes and validates included build dot-gradle history roots`(@TempDir temp: Path) {
        val store = LocalFileStore(temp.resolve("store"))
        val adapter = ArchiveProjectStateAdapter(store)
        val ws = temp.resolve("ws")
        val blHist = ws.resolve("build-logic/.gradle/9.7.1/executionHistory")
        Files.createDirectories(blHist)
        Files.writeString(blHist.resolve("executionHistory.bin"), "bl-hist")
        Files.write(blHist.resolve("executionHistory.lock"), ByteArray(17) { 2 })

        // Forbidden in OUTPUTS_ONLY
        val outOnly = adapter.captureWithReport(
            CaptureRequest(
                workspaceDir = ws,
                profile = ProjectStateProfile.OUTPUTS_ONLY,
                compatibility = baseCompat(),
                allowedLogicalPaths = listOf("build-logic/.gradle/9.7.1/executionHistory")
            )
        )
        assertTrue(outOnly.artifacts.isEmpty())
        assertEquals("FORBIDDEN_ROOT_FOR_PROFILE", outOnly.skippedPaths["build-logic/.gradle/9.7.1/executionHistory"])

        // Allowed and requiresSameWorkspacePath=true in INCREMENTAL_EXPERIMENTAL
        val exp = adapter.captureWithReport(
            CaptureRequest(
                workspaceDir = ws,
                profile = ProjectStateProfile.INCREMENTAL_EXPERIMENTAL,
                compatibility = baseCompat(),
                allowedLogicalPaths = listOf("build-logic/.gradle/9.7.1/executionHistory")
            )
        )
        assertEquals(1, exp.artifacts.size)
        assertTrue(exp.artifacts.single().compatibility.requiresSameWorkspacePath)
    }
}
