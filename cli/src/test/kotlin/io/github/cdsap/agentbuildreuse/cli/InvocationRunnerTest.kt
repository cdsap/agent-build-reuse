package io.github.cdsap.agentbuildreuse.cli

import io.github.cdsap.agentbuildreuse.core.journal.FileInvocationJournalStore
import io.github.cdsap.agentbuildreuse.core.model.InvocationOutcome
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertFalse
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test
import org.junit.jupiter.api.io.TempDir
import java.io.File
import java.nio.file.Path

class InvocationRunnerTest {

    @Test
    fun `extractRequestedTasks filters flags and flag arguments`() {
        val tasks = InvocationRunner.extractRequestedTasks(
            listOf("./gradlew", ":app:assemble", "--tests", "FooTest", "-Pfoo=bar", "-x", "lint", ":app:test")
        )
        assertEquals(listOf(":app:assemble", ":app:test"), tasks)
    }

    @Test
    fun `runner records success, failure, and rejects source mutation during build`(@TempDir temp: Path) {
        val repo = temp.toFile()
        runGit(repo, "init")
        runGit(repo, "config", "user.email", "test@example.com")
        runGit(repo, "config", "user.name", "Test")
        File(repo, "src.txt").writeText("initial\n")
        runGit(repo, "add", "src.txt")
        runGit(repo, "commit", "-m", "init")

        val store = FileInvocationJournalStore(temp.resolve(".agent-build-reuse/journal"))
        val runner = InvocationRunner(repo, store)

        // 1. Successful invocation
        val ok = runner.run(
            sessionId = "sess-run",
            command = listOf("sh", "-c", "echo ok"),
            injectGradleProperties = false,
            inheritIO = false
        )
        assertEquals(0, ok.exitCode)
        assertEquals(InvocationOutcome.SUCCEEDED, ok.invocationRecord.invocation.outcome)
        assertTrue(ok.invocationRecord.eligibleForCheckpoint)
        assertEquals(1L, ok.invocationRecord.invocation.sequence)

        // 2. Failing invocation cannot be mistaken for successful
        val fail = runner.run(
            sessionId = "sess-run",
            command = listOf("sh", "-c", "exit 42"),
            injectGradleProperties = false,
            inheritIO = false
        )
        assertEquals(42, fail.exitCode)
        assertEquals(InvocationOutcome.FAILED, fail.invocationRecord.invocation.outcome)
        assertFalse(fail.invocationRecord.eligibleForCheckpoint)
        assertEquals("INVOCATION_FAILED", fail.invocationRecord.ineligibilityReason)
        assertEquals(2L, fail.invocationRecord.invocation.sequence)

        // 3. Invocation that mutates tracked source during execution is marked ineligible
        val mutated = runner.run(
            sessionId = "sess-run",
            command = listOf("sh", "-c", "echo mutated > src.txt"),
            injectGradleProperties = false,
            inheritIO = false
        )
        assertEquals(0, mutated.exitCode)
        assertFalse(mutated.invocationRecord.eligibleForCheckpoint)
        assertEquals("SOURCE_CHANGED_DURING_BUILD", mutated.invocationRecord.ineligibilityReason)
        assertEquals(3, store.listInvocations("sess-run").size)
    }

    private fun runGit(dir: File, vararg args: String) {
        val p = ProcessBuilder(listOf("git") + args)
            .directory(dir)
            .redirectErrorStream(true)
            .start()
        val out = p.inputStream.bufferedReader().readText()
        assertEquals(0, p.waitFor(), "git ${args.joinToString(" ")} failed: $out")
    }
}
