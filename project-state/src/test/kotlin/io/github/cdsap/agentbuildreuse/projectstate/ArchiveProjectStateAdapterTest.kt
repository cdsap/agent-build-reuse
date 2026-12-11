package io.github.cdsap.agentbuildreuse.projectstate

import io.github.cdsap.agentbuildreuse.core.model.CompatibilityRequirements
import io.github.cdsap.agentbuildreuse.core.model.StateArtifact
import io.github.cdsap.agentbuildreuse.core.model.StateArtifactKind
import io.github.cdsap.agentbuildreuse.core.storage.LocalFileStore
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertFalse
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test
import org.junit.jupiter.api.io.TempDir
import java.io.ByteArrayOutputStream
import java.nio.file.Files
import java.nio.file.Path
import java.util.zip.ZipEntry
import java.util.zip.ZipOutputStream

class ArchiveProjectStateAdapterTest {

    private fun baseCompat() = CompatibilityRequirements(
        gradleVersion = "9.7.1",
        javaMajorVersion = "17",
        javaVendor = "Eclipse Adoptium",
        osFamily = "linux",
        osArch = "amd64",
        pluginVersions = mapOf("kotlin" to "2.4.0")
    )

    @Test
    fun `captures outputs-only in producer workspace and restores exact bytes in consumer workspace with stale cleanup`(@TempDir temp: Path) {
        val store = LocalFileStore(temp.resolve("store"))
        val adapter = ArchiveProjectStateAdapter(store)

        val producerWs = temp.resolve("producer")
        Files.createDirectories(producerWs.resolve("app/build/libs"))
        Files.createDirectories(producerWs.resolve("app/build/local-state"))
        Files.createDirectories(producerWs.resolve("app/src/main/java"))
        Files.writeString(producerWs.resolve("app/build/libs/app.jar"), "jar-bytes-v1")
        Files.writeString(producerWs.resolve("app/build/local-state/index.db"), "warm-local-state")
        Files.writeString(producerWs.resolve("app/src/main/java/Main.java"), "class Main {}")

        // Attempting to capture .gradle or src in OUTPUTS_ONLY is skipped/rejected
        val capture = adapter.captureWithReport(
            CaptureRequest(
                workspaceDir = producerWs,
                profile = ProjectStateProfile.OUTPUTS_ONLY,
                compatibility = baseCompat(),
                allowedLogicalPaths = listOf(
                    "app/build/libs",
                    "app/build/local-state",
                    ".gradle/9.7.1/executionHistory",
                    "app/src/main/java"
                )
            )
        )
        assertEquals(2, capture.artifacts.size)
        assertTrue(capture.skippedPaths.containsKey(".gradle/9.7.1/executionHistory"))
        assertTrue(capture.skippedPaths.containsKey("app/src/main/java"))

        // Consumer workspace has stale file inside app/build/libs and an unowned source file
        val consumerWs = temp.resolve("consumer")
        Files.createDirectories(consumerWs.resolve("app/build/libs"))
        Files.writeString(consumerWs.resolve("app/build/libs/stale.jar"), "stale-file")
        Files.createDirectories(consumerWs.resolve("app/src/main/java"))
        Files.writeString(consumerWs.resolve("app/src/main/java/Main.java"), "consumer-source")

        val restore = adapter.restoreWithReport(
            RestoreRequest(
                workspaceDir = consumerWs,
                artifacts = capture.artifacts,
                currentCompatibility = baseCompat(),
                allowExperimentalHistory = false
            )
        )
        assertEquals(2, restore.outcome.restoredArtifacts.size)
        assertTrue(restore.outcome.declinedReasons.isEmpty())
        assertEquals("jar-bytes-v1", Files.readString(consumerWs.resolve("app/build/libs/app.jar")))
        assertEquals("warm-local-state", Files.readString(consumerWs.resolve("app/build/local-state/index.db")))
        assertFalse(Files.exists(consumerWs.resolve("app/build/libs/stale.jar")), "Stale file inside owned root must be deleted")
        assertEquals("consumer-source", Files.readString(consumerWs.resolve("app/src/main/java/Main.java")), "Source files must never be modified")
    }

    @Test
    fun `rejects experimental history without opt-in, on different path, or on incompatible environment`(@TempDir temp: Path) {
        val store = LocalFileStore(temp.resolve("store"))
        val adapter = ArchiveProjectStateAdapter(store)

        val producerWs = temp.resolve("ws-same")
        Files.createDirectories(producerWs.resolve(".gradle/9.7.1/executionHistory"))
        Files.writeString(producerWs.resolve(".gradle/9.7.1/executionHistory/executionHistory.bin"), "hist")
        Files.writeString(producerWs.resolve(".gradle/9.7.1/executionHistory/executionHistory.lock"), "lock17bytes123456")

        val artifacts = adapter.capture(
            CaptureRequest(
                workspaceDir = producerWs,
                profile = ProjectStateProfile.INCREMENTAL_EXPERIMENTAL,
                compatibility = baseCompat(),
                allowedLogicalPaths = listOf(".gradle/9.7.1/executionHistory")
            )
        )
        assertEquals(1, artifacts.size)
        assertTrue(artifacts.single().compatibility.requiresSameWorkspacePath)

        // 1. Experimental history disabled by default -> declined
        val noOptIn = adapter.restore(
            RestoreRequest(producerWs, artifacts, baseCompat(), allowExperimentalHistory = false)
        )
        assertTrue(noOptIn.restoredArtifacts.isEmpty())
        assertEquals("EXPERIMENTAL_HISTORY_NOT_ENABLED", noOptIn.declinedReasons[".gradle/9.7.1/executionHistory"])

        // 2. Different workspace path -> declined
        val diffWs = temp.resolve("ws-different")
        Files.createDirectories(diffWs)
        val diffPath = adapter.restore(
            RestoreRequest(diffWs, artifacts, baseCompat(), allowExperimentalHistory = true)
        )
        assertTrue(diffPath.restoredArtifacts.isEmpty())
        assertEquals("INCOMPATIBLE_WORKSPACE_PATH", diffPath.declinedReasons[".gradle/9.7.1/executionHistory"])

        // 3. Incompatible Gradle version -> declined
        val badGradle = adapter.restore(
            RestoreRequest(producerWs, artifacts, baseCompat().copy(gradleVersion = "8.10.0"), allowExperimentalHistory = true)
        )
        assertTrue(badGradle.restoredArtifacts.isEmpty())
        assertTrue(badGradle.declinedReasons[".gradle/9.7.1/executionHistory"]!!.startsWith("INCOMPATIBLE_GRADLE_VERSION"))
    }

    @Test
    fun `rejects tampered blobs, path traversal archives, protected source collisions, and size bombs`(@TempDir temp: Path) {
        val store = LocalFileStore(temp.resolve("store"))
        val adapter = ArchiveProjectStateAdapter(store, RestoreLimits(maxUncompressedBytesPerArtifact = 1024))
        val ws = temp.resolve("consumer")
        Files.createDirectories(ws.resolve("src"))
        Files.writeString(ws.resolve("src/Keep.kt"), "original-source")
        Files.writeString(ws.resolve("build.gradle.kts"), "original-build")

        // 1. Path traversal archive
        val traversalZip = zipBytes(mapOf("app/build/../../evil.txt" to "pwned".toByteArray()))
        val traversalRef = store.put(traversalZip)
        val traversalArt = StateArtifact(
            kind = StateArtifactKind.OUTPUT_ARCHIVE,
            profile = ProjectStateProfile.OUTPUTS_ONLY.id,
            logicalPath = "app/build",
            blobDigest = traversalRef.digest,
            sizeBytes = traversalRef.sizeBytes,
            compatibility = baseCompat()
        )
        val resTraversal = adapter.restore(RestoreRequest(ws, listOf(traversalArt), baseCompat()))
        assertTrue(resTraversal.restoredArtifacts.isEmpty())
        assertTrue(resTraversal.declinedReasons["app/build"]!!.contains("PATH_TRAVERSAL"))
        assertFalse(Files.exists(ws.resolve("evil.txt")))

        // 2. Zip bomb exceeding maxUncompressedBytesPerArtifact (1024 B)
        val bombZip = zipBytes(mapOf("app/build/huge.bin" to ByteArray(4096) { 0x41 }))
        val bombRef = store.put(bombZip)
        val bombArt = traversalArt.copy(blobDigest = bombRef.digest, sizeBytes = bombRef.sizeBytes)
        val resBomb = adapter.restore(RestoreRequest(ws, listOf(bombArt), baseCompat()))
        assertTrue(resBomb.restoredArtifacts.isEmpty())
        assertEquals("SIZE_BOMB_LIMIT_EXCEEDED", resBomb.declinedReasons["app/build"])
        assertFalse(Files.exists(ws.resolve("app/build/huge.bin")))

        // 3. Tampered blob on disk
        val validZip = zipBytes(mapOf("app/build/ok.txt" to "ok".toByteArray()))
        val validRef = store.put(validZip)
        Files.writeString(store.blobPath(validRef.digest), "corrupted-bytes")
        val tamperedArt = traversalArt.copy(blobDigest = validRef.digest, sizeBytes = validRef.sizeBytes)
        val resTampered = adapter.restore(RestoreRequest(ws, listOf(tamperedArt), baseCompat()))
        assertTrue(resTampered.restoredArtifacts.isEmpty())
        assertTrue(resTampered.declinedReasons["app/build"]!!.startsWith("CORRUPTED_BLOB"))

        // 4. Protected source root artifact
        val srcRef = store.put(zipBytes(mapOf("src/Keep.kt" to "hacked".toByteArray())))
        val srcArt = traversalArt.copy(logicalPath = "src", blobDigest = srcRef.digest, sizeBytes = srcRef.sizeBytes)
        val resSrc = adapter.restore(RestoreRequest(ws, listOf(srcArt), baseCompat()))
        assertTrue(resSrc.restoredArtifacts.isEmpty())
        assertEquals("COLLIDES_WITH_PROTECTED_SOURCE_ROOT", resSrc.declinedReasons["src"])
        assertEquals("original-source", Files.readString(ws.resolve("src/Keep.kt")))
    }

    @Test
    fun `excludes kotlin incremental caches in outputs-only by default to cut bloat, with explicit opt-in`(@TempDir temp: Path) {
        val store = LocalFileStore(temp.resolve("store"))
        val adapter = ArchiveProjectStateAdapter(store)
        val ws = temp.resolve("producer")

        Files.createDirectories(ws.resolve("app/build/libs"))
        Files.createDirectories(ws.resolve("app/build/kotlin/compileKotlin/caches"))
        Files.writeString(ws.resolve("app/build/libs/app.jar"), "jar-bytes")
        // Simulate bulky Kotlin IC lookup caches (73%+ of archive in ABR-13)
        Files.write(ws.resolve("app/build/kotlin/compileKotlin/caches/lookups.bin"), ByteArray(64 * 1024) { 7 })

        // 1. Default OUTPUTS_ONLY trims app/build/kotlin when capturing app/build or explicitly naming app/build/kotlin
        val trimmed = adapter.captureWithReport(
            CaptureRequest(
                workspaceDir = ws,
                profile = ProjectStateProfile.OUTPUTS_ONLY,
                compatibility = baseCompat(),
                allowedLogicalPaths = listOf("app/build", "app/build/kotlin")
            )
        )
        assertEquals(1, trimmed.artifacts.size)
        assertEquals("KOTLIN_IC_EXCLUDED_IN_OUTPUTS_ONLY", trimmed.skippedPaths["app/build/kotlin"])
        assertEquals(1, trimmed.totalFiles)
        assertTrue(trimmed.totalUncompressedBytes < 1024L, "Kotlin IC cache should be trimmed by default")

        // 2. Explicit opt-in includes Kotlin IC in OUTPUTS_ONLY
        val optedIn = adapter.captureWithReport(
            CaptureRequest(
                workspaceDir = ws,
                profile = ProjectStateProfile.OUTPUTS_ONLY,
                compatibility = baseCompat(),
                allowedLogicalPaths = listOf("app/build"),
                includeKotlinIncrementalCachesInOutputsOnly = true
            )
        )
        assertEquals(2, optedIn.totalFiles)
        assertTrue(optedIn.totalUncompressedBytes > 64 * 1024L)

        // 3. INCREMENTAL_EXPERIMENTAL always retains Kotlin IC
        val exp = adapter.captureWithReport(
            CaptureRequest(
                workspaceDir = ws,
                profile = ProjectStateProfile.INCREMENTAL_EXPERIMENTAL,
                compatibility = baseCompat(),
                allowedLogicalPaths = listOf("app/build")
            )
        )
        assertEquals(2, exp.totalFiles)
        assertTrue(exp.totalUncompressedBytes > 64 * 1024L)
    }

    private fun zipBytes(entries: Map<String, ByteArray>): ByteArray {
        val baos = ByteArrayOutputStream()
        ZipOutputStream(baos).use { zos ->
            entries.forEach { (name, data) ->
                zos.putNextEntry(ZipEntry(name))
                zos.write(data)
                zos.closeEntry()
            }
        }
        return baos.toByteArray()
    }
}
