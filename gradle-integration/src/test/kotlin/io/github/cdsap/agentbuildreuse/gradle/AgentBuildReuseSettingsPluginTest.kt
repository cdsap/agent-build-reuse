package io.github.cdsap.agentbuildreuse.gradle

import io.github.cdsap.agentbuildreuse.core.journal.ActiveInvocationPointer
import io.github.cdsap.agentbuildreuse.core.journal.FileInvocationJournalStore
import io.github.cdsap.agentbuildreuse.core.model.TaskOutcome
import org.gradle.testkit.runner.GradleRunner
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertFalse
import org.junit.jupiter.api.Assertions.assertNotEquals
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test
import org.junit.jupiter.api.io.TempDir
import java.nio.file.Files
import java.nio.file.Path

class AgentBuildReuseSettingsPluginTest {

    @Test
    fun `records task outcomes across executed, up-to-date, from-cache, no-source, skipped, and failed`(@TempDir temp: Path) {
        val projectDir = temp.resolve("project")
        val journalDir = temp.resolve("journal")
        val localCacheDir = temp.resolve("local-cache")
        createSampleMultiProject(projectDir, localCacheDir)

        val store = FileInvocationJournalStore(journalDir)

        // 1. Cold run: EXECUTED, NO_SOURCE, SKIPPED
        store.writeActiveInvocation(ActiveInvocationPointer(sessionId = "s1", invocationId = "inv-cold", createdAt = "2026-12-10T00:00:00Z"))
        GradleRunner.create()
            .withProjectDir(projectDir.toFile())
            .withPluginClasspath()
            .withArguments(
                ":modA:generate", ":modB:generate", ":modA:emptyNoSource", ":modA:skippedTask",
                "--build-cache", "--parallel",
                "-PagentBuildReuse.journalDir=$journalDir",
                "-PagentBuildReuse.sessionId=s1"
            )
            .build()
        store.clearActiveInvocation("s1")

        val coldRecord = store.readTaskJournal("s1", "inv-cold")!!
        assertTrue(coldRecord.buildFinishedCleanly)
        assertFalse(coldRecord.anyTaskFailed)
        val coldMap = coldRecord.tasks.associate { it.taskPath to it.outcome }
        assertEquals(TaskOutcome.EXECUTED, coldMap[":modA:generate"])
        assertEquals(TaskOutcome.EXECUTED, coldMap[":modB:generate"])
        assertEquals(TaskOutcome.NO_SOURCE, coldMap[":modA:emptyNoSource"])
        assertEquals(TaskOutcome.SKIPPED, coldMap[":modA:skippedTask"])

        // 2. Repeat run: UP_TO_DATE
        store.writeActiveInvocation(ActiveInvocationPointer(sessionId = "s1", invocationId = "inv-utd", createdAt = "2026-12-10T00:00:01Z"))
        GradleRunner.create()
            .withProjectDir(projectDir.toFile())
            .withPluginClasspath()
            .withArguments(
                ":modA:generate", ":modB:generate",
                "--build-cache",
                "-PagentBuildReuse.journalDir=$journalDir",
                "-PagentBuildReuse.sessionId=s1"
            )
            .build()
        store.clearActiveInvocation("s1")

        val utdMap = store.readTaskJournal("s1", "inv-utd")!!.tasks.associate { it.taskPath to it.outcome }
        assertEquals(TaskOutcome.UP_TO_DATE, utdMap[":modA:generate"])
        assertEquals(TaskOutcome.UP_TO_DATE, utdMap[":modB:generate"])

        // 3. Clean build dir + --build-cache: FROM_CACHE
        projectDir.resolve("modA/build").toFile().deleteRecursively()
        store.writeActiveInvocation(ActiveInvocationPointer(sessionId = "s1", invocationId = "inv-cache", createdAt = "2026-12-10T00:00:02Z"))
        GradleRunner.create()
            .withProjectDir(projectDir.toFile())
            .withPluginClasspath()
            .withArguments(
                ":modA:generate",
                "--build-cache",
                "-PagentBuildReuse.journalDir=$journalDir",
                "-PagentBuildReuse.sessionId=s1"
            )
            .build()
        store.clearActiveInvocation("s1")

        val cacheMap = store.readTaskJournal("s1", "inv-cache")!!.tasks.associate { it.taskPath to it.outcome }
        assertEquals(TaskOutcome.FROM_CACHE, cacheMap[":modA:generate"])

        // 4. Failing task: FAILED & anyTaskFailed = true
        store.writeActiveInvocation(ActiveInvocationPointer(sessionId = "s1", invocationId = "inv-fail", createdAt = "2026-12-10T00:00:03Z"))
        GradleRunner.create()
            .withProjectDir(projectDir.toFile())
            .withPluginClasspath()
            .withArguments(
                ":modA:failingTask",
                "-PagentBuildReuse.journalDir=$journalDir",
                "-PagentBuildReuse.sessionId=s1"
            )
            .buildAndFail()
        store.clearActiveInvocation("s1")

        val failRecord = store.readTaskJournal("s1", "inv-fail")!!
        assertTrue(failRecord.anyTaskFailed)
        assertEquals(TaskOutcome.FAILED, failRecord.tasks.single { it.taskPath == ":modA:failingTask" }.outcome)
    }

    @Test
    fun `two builds at same source reuse Configuration Cache and produce distinct invocation IDs without cross-session leakage`(@TempDir temp: Path) {
        val projectDir = temp.resolve("cc-project")
        val journalDir = temp.resolve("journal")
        val localCacheDir = temp.resolve("local-cache")
        createSampleMultiProject(projectDir, localCacheDir)

        val store = FileInvocationJournalStore(journalDir)

        // Build 1: stores Configuration Cache
        val run1 = GradleRunner.create()
            .withProjectDir(projectDir.toFile())
            .withPluginClasspath()
            .withArguments(
                ":modA:generate", ":modB:generate",
                "--configuration-cache", "--parallel",
                "-PagentBuildReuse.journalDir=$journalDir",
                "-PagentBuildReuse.sessionId=session-cc"
            )
            .build()
        assertTrue(
            run1.output.contains("Configuration cache entry stored"),
            "Expected CC stored, got:\n${run1.output}"
        )

        // Build 2: reuses Configuration Cache at the same source
        val run2 = GradleRunner.create()
            .withProjectDir(projectDir.toFile())
            .withPluginClasspath()
            .withArguments(
                ":modA:generate", ":modB:generate",
                "--configuration-cache", "--parallel",
                "-PagentBuildReuse.journalDir=$journalDir",
                "-PagentBuildReuse.sessionId=session-cc"
            )
            .build()
        assertTrue(
            run2.output.contains("Reusing configuration cache"),
            "Expected CC reused, got:\n${run2.output}"
        )

        val journals = store.listTaskJournals("session-cc")
        assertEquals(2, journals.size, "Expected 2 distinct task journals across CC store + reuse")
        assertNotEquals(journals[0].invocationId, journals[1].invocationId)

        // Separate session has zero cross-session leakage
        assertTrue(store.listTaskJournals("other-session").isEmpty())
    }

    private fun createSampleMultiProject(projectDir: Path, localCacheDir: Path) {
        Files.createDirectories(projectDir.resolve("modA"))
        Files.createDirectories(projectDir.resolve("modB"))
        Files.writeString(
            projectDir.resolve("settings.gradle.kts"),
            """
            plugins {
                id("io.github.cdsap.agent-build-reuse")
            }
            rootProject.name = "test-multi"
            include(":modA", ":modB")
            buildCache {
                local {
                    isEnabled = true
                    directory = file("${localCacheDir.toAbsolutePath().toString().replace("\\", "/")}")
                }
            }
            """.trimIndent()
        )
        Files.writeString(projectDir.resolve("build.gradle.kts"), "")
        val moduleScript = """
            import org.gradle.api.DefaultTask
            import org.gradle.api.file.ConfigurableFileCollection
            import org.gradle.api.file.RegularFileProperty
            import org.gradle.api.tasks.CacheableTask
            import org.gradle.api.tasks.Input
            import org.gradle.api.tasks.InputFiles
            import org.gradle.api.tasks.OutputFile
            import org.gradle.api.tasks.PathSensitive
            import org.gradle.api.tasks.PathSensitivity
            import org.gradle.api.tasks.SkipWhenEmpty
            import org.gradle.api.tasks.TaskAction

            @CacheableTask
            abstract class GenerateTask : DefaultTask() {
                @get:Input
                abstract val content: org.gradle.api.provider.Property<String>
                @get:OutputFile
                abstract val outputFile: RegularFileProperty
                @TaskAction
                fun run() {
                    val out = outputFile.get().asFile
                    out.parentFile.mkdirs()
                    out.writeText(content.get())
                }
            }

            abstract class EmptySourceTask : DefaultTask() {
                @get:InputFiles
                @get:SkipWhenEmpty
                @get:PathSensitive(PathSensitivity.RELATIVE)
                abstract val sources: ConfigurableFileCollection
                @TaskAction
                fun run() {}
            }

            tasks.register<GenerateTask>("generate") {
                content.set("hello-" + project.name)
                outputFile.set(layout.buildDirectory.file("out.txt"))
            }
            tasks.register<EmptySourceTask>("emptyNoSource") {
                sources.from(layout.projectDirectory.dir("nonexistent"))
            }
            tasks.register("skippedTask") {
                onlyIf { false }
                doLast { println("should not run") }
            }
            tasks.register("failingTask") {
                doLast { throw RuntimeException("intentional failure") }
            }
        """.trimIndent()
        Files.writeString(projectDir.resolve("modA/build.gradle.kts"), moduleScript)
        Files.writeString(projectDir.resolve("modB/build.gradle.kts"), moduleScript)
    }
}
