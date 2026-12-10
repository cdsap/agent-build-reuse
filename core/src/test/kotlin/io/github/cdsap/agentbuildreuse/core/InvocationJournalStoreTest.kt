package io.github.cdsap.agentbuildreuse.core

import io.github.cdsap.agentbuildreuse.core.digest.Digests
import io.github.cdsap.agentbuildreuse.core.identity.WorkingTreeIdentityImpl
import io.github.cdsap.agentbuildreuse.core.journal.ActiveInvocationPointer
import io.github.cdsap.agentbuildreuse.core.journal.ArgumentRedactor
import io.github.cdsap.agentbuildreuse.core.journal.CacheServiceEvent
import io.github.cdsap.agentbuildreuse.core.journal.FileInvocationJournalStore
import io.github.cdsap.agentbuildreuse.core.journal.InvocationRecord
import io.github.cdsap.agentbuildreuse.core.journal.TaskJournalRecord
import io.github.cdsap.agentbuildreuse.core.model.BuildInvocation
import io.github.cdsap.agentbuildreuse.core.model.CacheOrigin
import io.github.cdsap.agentbuildreuse.core.model.InvocationOutcome
import io.github.cdsap.agentbuildreuse.core.model.SourceState
import io.github.cdsap.agentbuildreuse.core.model.TaskExecution
import io.github.cdsap.agentbuildreuse.core.model.TaskOutcome
import io.github.cdsap.agentbuildreuse.core.model.ToolchainInfo
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertFalse
import org.junit.jupiter.api.Assertions.assertNotEquals
import org.junit.jupiter.api.Assertions.assertNull
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test
import org.junit.jupiter.api.io.TempDir
import java.io.File
import java.nio.file.Files
import java.nio.file.Path

class InvocationJournalStoreTest {

    @Test
    fun `argument redactor strips secrets and basic auth URLs`() {
        val redacted = ArgumentRedactor.redact(
            listOf(
                "./gradlew",
                ":app:assemble",
                "-PapiToken=super-secret-123",
                "-PnormalProp=hello",
                "--password",
                "hunter2",
                "-PcacheUrl=https://alice:topsecret@cache.example.com/cache/"
            )
        )
        assertEquals(
            listOf(
                "./gradlew",
                ":app:assemble",
                "-PapiToken=<REDACTED>",
                "-PnormalProp=hello",
                "--password",
                "<REDACTED>",
                "-PcacheUrl=https://<REDACTED>:<REDACTED>@cache.example.com/cache/"
            ),
            redacted
        )
    }

    @Test
    fun `journal store sequences invocations, tasks, pointers, and cache events cleanly`(@TempDir temp: Path) {
        val store = FileInvocationJournalStore(temp)
        assertEquals(1L, store.nextSequence("sess-1"))

        val pointer = ActiveInvocationPointer(
            sessionId = "sess-1",
            invocationId = "inv-1",
            createdAt = "2026-12-10T00:00:00Z"
        )
        store.writeActiveInvocation(pointer)
        assertEquals(pointer, store.readActiveInvocation("sess-1"))
        store.clearActiveInvocation("sess-1")
        assertNull(store.readActiveInvocation("sess-1"))

        val taskRecord = TaskJournalRecord(
            invocationId = "inv-1",
            sessionId = "sess-1",
            buildIdentity = "sample",
            tasks = listOf(
                TaskExecution(
                    invocationId = "inv-1",
                    buildIdentity = "sample",
                    taskPath = ":app:compileKotlin",
                    outcome = TaskOutcome.EXECUTED,
                    durationMs = 420
                )
            ),
            recordedAt = "2026-12-10T00:00:01Z",
            buildFinishedCleanly = true,
            anyTaskFailed = false
        )
        store.writeTaskJournal(taskRecord)
        assertEquals(taskRecord, store.readTaskJournal("sess-1", "inv-1"))

        val invRecord = InvocationRecord(
            invocation = BuildInvocation(
                invocationId = "inv-1",
                sessionId = "sess-1",
                sequence = 1L,
                sourceBefore = SourceState(
                    gitTreeSha = "a".repeat(40),
                    headCommitSha = "b".repeat(40),
                    externalInputsDigest = Digests.sha256("none")
                ),
                sourceAfter = SourceState(
                    gitTreeSha = "a".repeat(40),
                    headCommitSha = "b".repeat(40),
                    externalInputsDigest = Digests.sha256("none")
                ),
                requestedTasks = listOf(":app:assemble"),
                toolchain = ToolchainInfo("9.7.1", "17", "Temurin", "Linux", "amd64"),
                outcome = InvocationOutcome.SUCCEEDED,
                startedAt = "2026-12-10T00:00:00Z",
                finishedAt = "2026-12-10T00:00:02Z"
            ),
            completed = true,
            eligibleForCheckpoint = true,
            exitCode = 0,
            tasks = taskRecord.tasks
        )
        store.saveInvocation(invRecord)
        assertEquals(2L, store.nextSequence("sess-1"))
        assertEquals(listOf(invRecord), store.listInvocations("sess-1"))

        val cacheEvent = CacheServiceEvent(
            invocationId = "inv-1",
            sessionId = "sess-1",
            nativeKey = "deadbeef0123456789",
            operation = "STORE",
            origin = CacheOrigin.STAGING_LOCAL,
            hit = false,
            sizeBytes = 1024,
            payloadDigest = Digests.sha256("bytes"),
            timestamp = "2026-12-10T00:00:01Z"
        )
        store.appendCacheEvent(cacheEvent)
        assertEquals(listOf(cacheEvent), store.readCacheEvents("sess-1", "inv-1"))
    }

    @Test
    fun `working tree identity reflects unstaged edits without mutating real git index`(@TempDir temp: Path) {
        val repo = temp.toFile()
        runGit(repo, "init")
        runGit(repo, "config", "user.email", "test@example.com")
        runGit(repo, "config", "user.name", "Test User")

        val file = File(repo, "Hello.txt")
        file.writeText("v1\n")
        runGit(repo, "add", "Hello.txt")
        runGit(repo, "commit", "-m", "init")

        val identity = WorkingTreeIdentityImpl(repo)
        val cleanState = identity.computeSourceState()
        assertEquals(identity.computeCommitTreeSha("HEAD"), cleanState.gitTreeSha)
        assertFalse(cleanState.hasStagedChanges)
        assertFalse(cleanState.hasUnstagedChanges)

        // Modify tracked file without staging
        file.writeText("v2-unstaged\n")
        val dirtyState = identity.computeSourceState()
        assertNotEquals(cleanState.gitTreeSha, dirtyState.gitTreeSha)
        assertTrue(dirtyState.hasUnstagedChanges)
        assertFalse(dirtyState.hasStagedChanges)

        // Verify real git index was NOT mutated (staged tree still equals HEAD tree)
        assertEquals(cleanState.gitTreeSha, identity.computeStagedTreeSha())

        // Stage the change -> staged tree now matches dirtyState.gitTreeSha
        runGit(repo, "add", "Hello.txt")
        assertEquals(dirtyState.gitTreeSha, identity.computeStagedTreeSha())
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
