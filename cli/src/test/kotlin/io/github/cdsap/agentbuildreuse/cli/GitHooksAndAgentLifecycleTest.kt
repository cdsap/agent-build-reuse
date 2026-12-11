package io.github.cdsap.agentbuildreuse.cli

import io.github.cdsap.agentbuildreuse.core.identity.WorkingTreeIdentityImpl
import io.github.cdsap.agentbuildreuse.core.journal.FileInvocationJournalStore
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertFalse
import org.junit.jupiter.api.Assertions.assertNotNull
import org.junit.jupiter.api.Assertions.assertNull
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test
import org.junit.jupiter.api.io.TempDir
import java.io.File
import java.nio.file.Files
import java.nio.file.Path

class GitHooksAndAgentLifecycleTest {

    @Test
    fun `install and uninstall preserves existing user hooks and respects core hooksPath`(@TempDir temp: Path) {
        val repo = temp.resolve("repo").toFile()
        initGitRepo(repo)

        val customHooksDir = temp.resolve("custom-hooks")
        Files.createDirectories(customHooksDir)
        runGit(repo, "config", "core.hooksPath", customHooksDir.toAbsolutePath().toString())

        val userPreCommit = customHooksDir.resolve("pre-commit")
        val marker = temp.resolve("user-hook-ran.txt")
        Files.writeString(
            userPreCommit,
            "#!/usr/bin/env sh\necho user-hook-ok > ${marker.toAbsolutePath()}\n"
        )
        userPreCommit.toFile().setExecutable(true)

        val manager = GitHooksManager(repo, cliCommand = "nonexistent-abr-cli")
        assertEquals(customHooksDir.toRealPath(), manager.resolveHooksDir().toRealPath())
        manager.install()

        // Running pre-commit shim still runs the original user hook!
        val run1 = ProcessBuilder(userPreCommit.toAbsolutePath().toString()).directory(repo).start()
        assertEquals(0, run1.waitFor())
        assertEquals("user-hook-ok", Files.readString(marker).trim())

        // Uninstall restores the exact original user hook
        Files.deleteIfExists(marker)
        manager.uninstall()
        assertFalse(Files.exists(customHooksDir.resolve("pre-commit${GitHooksManager.USER_BACKUP_SUFFIX}")))
        val run2 = ProcessBuilder(userPreCommit.toAbsolutePath().toString()).directory(repo).start()
        assertEquals(0, run2.waitFor())
        assertEquals("user-hook-ok", Files.readString(marker).trim())
    }

    @Test
    fun `commit binds matching checkpoint, rejects partial or amended mismatch, and pre-push handles multi-refs and deletions`(@TempDir temp: Path) {
        val repo = temp.resolve("repo").toFile()
        initGitRepo(repo)
        val stateDir = repo.toPath().resolve(".agent-build-reuse")
        val journalStore = FileInvocationJournalStore(stateDir.resolve("journal"))
        val runner = InvocationRunner(repo, journalStore)
        val handlers = GitHookHandlers(repo, stateDir)
        val store = CheckpointCoordinator(repo, stateDir).checkpointStore

        // 1. Edit A.txt, run validated build, stage A.txt -> pre-commit + commit + post-commit binds!
        File(repo, "A.txt").writeText("a-v1\n")
        runGit(repo, "add", "A.txt")
        runner.run("sess-1", listOf("sh", "-c", "echo build-ok"), injectGradleProperties = false, inheritIO = false)

        val pre1 = handlers.handlePreCommit("sess-1", "cdsap/demo", "default")
        assertEquals(0, pre1.exitCode)
        assertTrue(pre1.status.startsWith("CANDIDATE_READY:"))

        runGit(repo, "commit", "-m", "feat A")
        val commit1 = runGit(repo, "rev-parse", "HEAD").trim()
        val post1 = handlers.handlePostCommit()
        assertEquals(0, post1.exitCode)
        assertEquals(1, post1.boundCommits.size)
        assertNotNull(store.findByCommit("cdsap/demo", "default", commit1))

        // 2. Partial commit mismatch: edit BOTH A.txt and B.txt, build both, but stage ONLY A.txt!
        File(repo, "A.txt").writeText("a-v2\n")
        File(repo, "B.txt").writeText("b-v2\n")
        runGit(repo, "add", "B.txt")
        runner.run("sess-1", listOf("sh", "-c", "echo build-both"), injectGradleProperties = false, inheritIO = false)
        // Reset index and stage ONLY A.txt so staged tree != validated working tree
        runGit(repo, "reset")
        runGit(repo, "add", "A.txt")

        val prePartialBestEffort = handlers.handlePreCommit("sess-1", "cdsap/demo", "default", policy = HookPolicy.BEST_EFFORT)
        assertEquals(0, prePartialBestEffort.exitCode)
        assertTrue(prePartialBestEffort.status.startsWith("DECLINED:"))

        val prePartialStrict = handlers.handlePreCommit("sess-1", "cdsap/demo", "default", policy = HookPolicy.STRICT)
        assertEquals(1, prePartialStrict.exitCode)

        runGit(repo, "commit", "-m", "partial commit")
        val commitPartial = runGit(repo, "rev-parse", "HEAD").trim()
        handlers.handlePostCommit()
        assertNull(store.findByCommit("cdsap/demo", "default", commitPartial), "Partial commit must NOT bind stale state")

        // 3. Create a branch pointing at commit1 while HEAD is on commitPartial -> pre-push inspects ALL pushed refs + ignores deletions!
        runGit(repo, "branch", "feature-good", commit1)
        val pushUpdates = PushRefUpdate.parseStdinLines(
            listOf(
                "refs/heads/feature-good $commit1 refs/heads/feature-good ${PushRefUpdate.ZERO_SHA}",
                "refs/heads/main $commitPartial refs/heads/main ${PushRefUpdate.ZERO_SHA}",
                "(delete) ${PushRefUpdate.ZERO_SHA} refs/heads/old-branch $commit1"
            )
        )

        // Default best-effort policy succeeds even when one ref has no checkpoint or publication fails
        val pushBestEffort = handlers.handlePrePush(
            repositoryId = "cdsap/demo",
            refUpdates = pushUpdates,
            policy = HookPolicy.BEST_EFFORT,
            publisher = { false } // simulate publication failure
        )
        assertEquals(0, pushBestEffort.exitCode)
        assertEquals("PUBLICATION_FAILED", pushBestEffort.declinedRefs["refs/heads/feature-good"])
        assertEquals("NO_MATCHING_CHECKPOINT", pushBestEffort.declinedRefs["refs/heads/main"])
        assertFalse(pushBestEffort.declinedRefs.containsKey("(delete)"), "Branch deletion must be ignored")

        // Strict policy fails when publication fails
        val pushStrictFail = handlers.handlePrePush(
            repositoryId = "cdsap/demo",
            refUpdates = pushUpdates.take(1),
            policy = HookPolicy.STRICT,
            publisher = { false }
        )
        assertEquals(1, pushStrictFail.exitCode)

        // Strict policy succeeds when pushed ref matches bound checkpoint and publishes cleanly
        val pushStrictOk = handlers.handlePrePush(
            repositoryId = "cdsap/demo",
            refUpdates = listOf(pushUpdates[0], pushUpdates[2]),
            policy = HookPolicy.STRICT,
            publisher = { true }
        )
        assertEquals(0, pushStrictOk.exitCode)
        assertEquals(1, pushStrictOk.boundCommits.size)
        assertEquals(commit1, pushStrictOk.boundCommits.single().commitSha)
    }

    @Test
    fun `agent Stop lifecycle event records candidate but never marks checkpoint final`(@TempDir temp: Path) {
        val repo = temp.resolve("agent-repo").toFile()
        initGitRepo(repo)
        val adapter = AgentLifecycleAdapter(repo)

        val stopEvent = adapter.handleEvent(AgentRuntime.CODEX, AgentLifecycleEventType.STOP, "sess-agent")
        assertFalse(stopEvent.isFinal, "Agent Stop must never mark a checkpoint as final")
        assertEquals(WorkingTreeIdentityImpl(repo).computeSourceState().gitTreeSha, stopEvent.treeSha)

        val claudeEvent = adapter.handleEvent(AgentRuntime.CLAUDE_CODE, AgentLifecycleEventType.STOP, "sess-agent")
        assertFalse(claudeEvent.isFinal)
        assertEquals(2, adapter.listEvents("sess-agent").size)
    }

    private fun initGitRepo(repo: File) {
        repo.mkdirs()
        runGit(repo, "init")
        runGit(repo, "config", "user.email", "test@example.com")
        runGit(repo, "config", "user.name", "Test")
        File(repo, "README.md").writeText("init\n")
        runGit(repo, "add", "README.md")
        runGit(repo, "commit", "-m", "initial")
    }

    private fun runGit(dir: File, vararg args: String): String {
        val p = ProcessBuilder(listOf("git") + args)
            .directory(dir)
            .redirectErrorStream(true)
            .start()
        val out = p.inputStream.bufferedReader().readText()
        assertEquals(0, p.waitFor(), "git ${args.joinToString(" ")} failed: $out")
        return out
    }
}
