package io.github.cdsap.agentbuildreuse.gradle

import io.github.cdsap.agentbuildreuse.core.digest.Digests
import io.github.cdsap.agentbuildreuse.core.model.CompatibilityRequirements
import io.github.cdsap.agentbuildreuse.core.storage.LocalFileStore
import io.github.cdsap.agentbuildreuse.projectstate.ArchiveProjectStateAdapter
import io.github.cdsap.agentbuildreuse.projectstate.CaptureRequest
import io.github.cdsap.agentbuildreuse.projectstate.ProjectStateProfile
import io.github.cdsap.agentbuildreuse.projectstate.RestoreRequest
import org.gradle.testkit.runner.GradleRunner
import org.gradle.testkit.runner.TaskOutcome
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test
import org.junit.jupiter.api.io.TempDir
import java.nio.file.Files
import java.nio.file.Path

class ProjectStateGradleRestoreTest {

    @Test
    fun `restored incremental state yields UP-TO-DATE on same path, rebuilds cleanly after edit, and rejects different path`(@TempDir temp: Path) {
        val store = LocalFileStore(temp.resolve("blob-store"))
        val adapter = ArchiveProjectStateAdapter(store)
        val samePathWs = temp.resolve("ws-same")
        val compat = CompatibilityRequirements(
            gradleVersion = "9.7.1",
            javaMajorVersion = System.getProperty("java.version", "17").substringBefore('.'),
            javaVendor = System.getProperty("java.vendor", "unknown"),
            osFamily = System.getProperty("os.name", "unknown").substringBefore(' ').lowercase(),
            osArch = System.getProperty("os.arch", "unknown")
        )

        // 1. Producer builds project in samePathWs
        writeJavaProject(samePathWs, "v1")
        val prodRun = GradleRunner.create()
            .withProjectDir(samePathWs.toFile())
            .withArguments(":jar", "--no-configuration-cache")
            .build()
        assertEquals(TaskOutcome.SUCCESS, prodRun.task(":compileJava")?.outcome)
        assertEquals(TaskOutcome.SUCCESS, prodRun.task(":jar")?.outcome)
        val cleanJarDigestV1 = Digests.sha256File(samePathWs.resolve("build/libs/state-demo.jar"))

        val gradleVerDir = Files.list(samePathWs.resolve(".gradle")).use { s ->
            s.map { it.fileName.toString() }.filter { it.first().isDigit() }.findFirst().orElseThrow()
        }

        val capture = adapter.captureWithReport(
            CaptureRequest(
                workspaceDir = samePathWs,
                profile = ProjectStateProfile.INCREMENTAL_EXPERIMENTAL,
                compatibility = compat.copy(gradleVersion = gradleVerDir),
                allowedLogicalPaths = listOf(
                    "build",
                    ".gradle/$gradleVerDir/executionHistory",
                    ".gradle/$gradleVerDir/fileHashes",
                    ".gradle/$gradleVerDir/fileChanges",
                    ".gradle/$gradleVerDir/checksums",
                    ".gradle/buildOutputCleanup"
                )
            )
        )
        assertTrue(capture.artifacts.size >= 5)

        // 2. Wipe workspace completely to simulate fresh CI container at the same checkout path
        samePathWs.toFile().deleteRecursively()
        writeJavaProject(samePathWs, "v1")

        val restoreSame = adapter.restoreWithReport(
            RestoreRequest(
                workspaceDir = samePathWs,
                artifacts = capture.artifacts,
                currentCompatibility = compat.copy(gradleVersion = gradleVerDir),
                allowExperimentalHistory = true
            )
        )
        assertEquals(capture.artifacts.size, restoreSame.outcome.restoredArtifacts.size)
        assertTrue(restoreSame.outcome.declinedReasons.isEmpty())

        // Normal Gradle build achieves genuine UP-TO-DATE!
        val ciRun = GradleRunner.create()
            .withProjectDir(samePathWs.toFile())
            .withArguments(":jar", "--no-configuration-cache")
            .build()
        assertEquals(TaskOutcome.UP_TO_DATE, ciRun.task(":compileJava")?.outcome)
        assertEquals(TaskOutcome.UP_TO_DATE, ciRun.task(":jar")?.outcome)
        assertEquals(cleanJarDigestV1, Digests.sha256File(samePathWs.resolve("build/libs/state-demo.jar")))

        // 3. Subsequent source edit rebuilds cleanly and matches clean v2 reference
        writeJavaProject(samePathWs, "v2-edited")
        val editRun = GradleRunner.create()
            .withProjectDir(samePathWs.toFile())
            .withArguments(":jar", "--no-configuration-cache")
            .build()
        assertEquals(TaskOutcome.SUCCESS, editRun.task(":compileJava")?.outcome)
        assertEquals(TaskOutcome.SUCCESS, editRun.task(":jar")?.outcome)
        val editedJarDigest = Digests.sha256File(samePathWs.resolve("build/libs/state-demo.jar"))

        // Compare against fresh clean v2 reference build
        val refV2Ws = temp.resolve("ref-v2")
        writeJavaProject(refV2Ws, "v2-edited")
        GradleRunner.create()
            .withProjectDir(refV2Ws.toFile())
            .withArguments(":jar", "--no-configuration-cache")
            .build()
        assertEquals(Digests.sha256File(refV2Ws.resolve("build/libs/state-demo.jar")), editedJarDigest)

        // 4. Restoring incremental history into a different path rejects history artifacts cleanly
        val diffWs = temp.resolve("ws-different")
        writeJavaProject(diffWs, "v1")
        val restoreDiff = adapter.restoreWithReport(
            RestoreRequest(
                workspaceDir = diffWs,
                artifacts = capture.artifacts,
                currentCompatibility = compat.copy(gradleVersion = gradleVerDir),
                allowExperimentalHistory = true
            )
        )
        assertTrue(restoreDiff.outcome.declinedReasons.values.any { it == "INCOMPATIBLE_WORKSPACE_PATH" })
    }

    private fun writeJavaProject(dir: Path, version: String) {
        Files.createDirectories(dir.resolve("src/main/java/com/example"))
        Files.writeString(dir.resolve("settings.gradle.kts"), "rootProject.name = \"state-demo\"\n")
        Files.writeString(
            dir.resolve("build.gradle.kts"),
            """
            plugins { java }
            tasks.withType<org.gradle.api.tasks.bundling.AbstractArchiveTask>().configureEach {
                isPreserveFileTimestamps = false
                isReproducibleFileOrder = true
            }
            """.trimIndent()
        )
        Files.writeString(
            dir.resolve("src/main/java/com/example/Hello.java"),
            "package com.example; public class Hello { public static String v() { return \"$version\"; } }\n"
        )
    }
}
