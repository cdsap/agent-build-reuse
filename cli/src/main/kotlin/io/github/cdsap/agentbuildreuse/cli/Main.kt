package io.github.cdsap.agentbuildreuse.cli

import io.github.cdsap.agentbuildreuse.core.digest.Digests
import io.github.cdsap.agentbuildreuse.core.identity.WorkingTreeIdentityImpl
import io.github.cdsap.agentbuildreuse.core.journal.FileInvocationJournalStore
import io.github.cdsap.agentbuildreuse.core.model.SchemaVersions
import io.github.cdsap.agentbuildreuse.core.session.SessionJournal
import io.github.cdsap.agentbuildreuse.core.storage.FileSessionStore
import java.io.File
import java.nio.file.Path
import kotlin.system.exitProcess

object CliMetadata {
    const val VERSION: String = "0.1.0-SNAPSHOT"
    const val PROTOCOL_VERSION: Int = SchemaVersions.V1
}

fun main(args: Array<String>) {
    val exitCode = executeCli(args.toList(), File(System.getProperty("user.dir")))
    if (exitCode != 0) {
        exitProcess(exitCode)
    }
}

fun executeCli(args: List<String>, workingDir: File): Int {
    if (args.isEmpty()) {
        printUsage()
        return 0
    }
    val stateDir = workingDir.resolve(".agent-build-reuse")
    val sessionStore = FileSessionStore(stateDir.resolve("sessions"))
    val sessionJournal = SessionJournal(sessionStore)
    val journalStore = FileInvocationJournalStore(stateDir.resolve("journal").toPath())

    return when (args.first()) {
        "version", "--version", "-v" -> {
            println("agent-build-reuse ${CliMetadata.VERSION} (schema v${CliMetadata.PROTOCOL_VERSION})")
            0
        }
        "session" -> handleSession(args.drop(1), workingDir, sessionJournal, journalStore)
        "run" -> handleRun(args.drop(1), workingDir, sessionJournal, journalStore)
        else -> {
            printUsage()
            1
        }
    }
}

private fun handleSession(
    args: List<String>,
    workingDir: File,
    sessionJournal: SessionJournal,
    journalStore: FileInvocationJournalStore
): Int {
    val sub = args.firstOrNull() ?: "status"
    val repoId = workingDir.name.ifBlank { "local-repo" }
    return when (sub) {
        "start" -> {
            val identity = WorkingTreeIdentityImpl(workingDir)
            val sourceState = identity.computeSourceState(emptyMap())
            val worktreeId = Digests.sha256(workingDir.canonicalPath).removePrefix(Digests.SHA256_PREFIX).take(16)
            val session = sessionJournal.startSession(
                repositoryId = repoId,
                worktreeId = worktreeId,
                baseCommitSha = sourceState.headCommitSha ?: "0".repeat(40),
                sourceState = sourceState
            )
            println("Started session ${session.sessionId} (tree=${sourceState.gitTreeSha})")
            0
        }
        "status" -> {
            val latest = sessionJournal.getLatestSession(repoId)
            if (latest == null) {
                println("No active session found.")
                return 0
            }
            val invocations = journalStore.listInvocations(latest.sessionId)
            println("Session: ${latest.sessionId} (active=${latest.finishedAt == null}, invocations=${invocations.size})")
            invocations.forEach { rec ->
                println("  #${rec.invocation.sequence} ${rec.invocation.invocationId} outcome=${rec.invocation.outcome} eligible=${rec.eligibleForCheckpoint} tasks=${rec.tasks.size}")
            }
            0
        }
        "end" -> {
            val sessionId = args.getOrNull(1) ?: sessionJournal.getLatestSession(repoId)?.sessionId
            if (sessionId == null) {
                println("No session to end.")
                return 1
            }
            sessionJournal.endSession(sessionId)
            println("Ended session $sessionId")
            0
        }
        else -> {
            println("Unknown session subcommand: $sub")
            1
        }
    }
}

private fun handleRun(
    args: List<String>,
    workingDir: File,
    sessionJournal: SessionJournal,
    journalStore: FileInvocationJournalStore
): Int {
    val separatorIdx = args.indexOf("--")
    val optionTokens = if (separatorIdx >= 0) args.subList(0, separatorIdx) else emptyList()
    val cmdTokens = if (separatorIdx >= 0) args.subList(separatorIdx + 1, args.size) else args
    if (cmdTokens.isEmpty()) {
        System.err.println("Usage: agent-build-reuse run [--session <id>] -- <command...>")
        return 1
    }
    var explicitSessionId: String? = null
    var i = 0
    while (i < optionTokens.size) {
        if (optionTokens[i] == "--session" && i + 1 < optionTokens.size) {
            explicitSessionId = optionTokens[i + 1]
            i += 2
        } else {
            i++
        }
    }
    val repoId = workingDir.name.ifBlank { "local-repo" }
    val sessionId = explicitSessionId
        ?: sessionJournal.getLatestSession(repoId)?.takeIf { it.finishedAt == null }?.sessionId
        ?: "default"

    val runner = InvocationRunner(workingDir, journalStore)
    val result = runner.run(sessionId = sessionId, command = cmdTokens)
    return result.exitCode
}

private fun printUsage() {
    println(
        """
        agent-build-reuse ${CliMetadata.VERSION} (schema v${CliMetadata.PROTOCOL_VERSION})
        Usage:
          agent-build-reuse session [start|status|end]
          agent-build-reuse run [--session <id>] -- ./gradlew ...
          agent-build-reuse version
        """.trimIndent()
    )
}
