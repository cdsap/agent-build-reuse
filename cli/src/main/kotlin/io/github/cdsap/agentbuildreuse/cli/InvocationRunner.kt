package io.github.cdsap.agentbuildreuse.cli

import io.github.cdsap.agentbuildreuse.core.identity.WorkingTreeIdentity
import io.github.cdsap.agentbuildreuse.core.identity.WorkingTreeIdentityImpl
import io.github.cdsap.agentbuildreuse.core.journal.ActiveInvocationPointer
import io.github.cdsap.agentbuildreuse.core.journal.ArgumentRedactor
import io.github.cdsap.agentbuildreuse.core.journal.FileInvocationJournalStore
import io.github.cdsap.agentbuildreuse.core.journal.InvocationRecord
import io.github.cdsap.agentbuildreuse.core.model.BuildInvocation
import io.github.cdsap.agentbuildreuse.core.model.InvocationOutcome
import io.github.cdsap.agentbuildreuse.core.model.ToolchainInfo
import java.io.File
import java.nio.file.Path
import java.time.Instant
import java.util.UUID

data class RunResult(
    val invocationRecord: InvocationRecord,
    val exitCode: Int
)

class InvocationRunner(
    private val workingDir: File,
    private val journalStore: FileInvocationJournalStore,
    private val identityProvider: WorkingTreeIdentity = WorkingTreeIdentityImpl(workingDir)
) {
    fun run(
        sessionId: String,
        command: List<String>,
        externalInputs: Map<String, String> = emptyMap(),
        injectGradleProperties: Boolean = true,
        inheritIO: Boolean = true
    ): RunResult {
        require(command.isNotEmpty()) { "Command must not be empty" }

        val invocationId = "inv-${UUID.randomUUID()}"
        val sequence = journalStore.nextSequence(sessionId)
        val startedAt = Instant.now().toString()
        val sourceBefore = identityProvider.computeSourceState(externalInputs)
        val requestedTasks = extractRequestedTasks(command)
        val redactedArgs = ArgumentRedactor.redact(command)
        val toolchain = detectToolchain()

        val initialInvocation = BuildInvocation(
            invocationId = invocationId,
            sessionId = sessionId,
            sequence = sequence,
            sourceBefore = sourceBefore,
            sourceAfter = null,
            requestedTasks = requestedTasks,
            redactedArguments = redactedArgs,
            toolchain = toolchain,
            outcome = InvocationOutcome.INCOMPLETE,
            startedAt = startedAt,
            finishedAt = null
        )

        // Persist INCOMPLETE record before launching the build so killed/crashed runs remain ineligible.
        journalStore.saveInvocation(
            InvocationRecord(
                invocation = initialInvocation,
                completed = false,
                eligibleForCheckpoint = false,
                ineligibilityReason = "INCOMPLETE_BUILD"
            )
        )

        journalStore.writeActiveInvocation(
            ActiveInvocationPointer(
                sessionId = sessionId,
                invocationId = invocationId,
                createdAt = startedAt
            )
        )

        val effectiveCommand = if (injectGradleProperties && isGradleCommand(command.first())) {
            augmentGradleCommand(command, journalStore.sessionDir(sessionId).parent.parent, sessionId)
        } else {
            command
        }

        var exitCode = -1
        var canceled = false
        try {
            val pb = ProcessBuilder(effectiveCommand).directory(workingDir)
            if (inheritIO) {
                pb.inheritIO()
            } else {
                pb.redirectErrorStream(true)
            }
            val process = pb.start()
            if (!inheritIO) {
                process.inputStream.bufferedReader().readText()
            }
            exitCode = process.waitFor()
        } catch (_: InterruptedException) {
            Thread.currentThread().interrupt()
            canceled = true
        } finally {
            journalStore.clearActiveInvocation(sessionId)
        }

        val finishedAt = Instant.now().toString()
        val sourceAfter = identityProvider.computeSourceState(externalInputs)
        val taskRecord = journalStore.readTaskJournal(sessionId, invocationId)

        val outcome = when {
            canceled -> InvocationOutcome.CANCELED
            exitCode == 0 && (taskRecord == null || !taskRecord.anyTaskFailed) -> InvocationOutcome.SUCCEEDED
            else -> InvocationOutcome.FAILED
        }

        val sourceChangedDuringBuild = sourceBefore.gitTreeSha != sourceAfter.gitTreeSha ||
            sourceBefore.externalInputsDigest != sourceAfter.externalInputsDigest

        val (eligible, reason) = when {
            outcome == InvocationOutcome.CANCELED -> false to "INVOCATION_CANCELED"
            outcome != InvocationOutcome.SUCCEEDED -> false to "INVOCATION_FAILED"
            sourceChangedDuringBuild -> false to "SOURCE_CHANGED_DURING_BUILD"
            taskRecord != null && !taskRecord.buildFinishedCleanly -> false to "TASK_JOURNAL_INCOMPLETE"
            else -> true to null
        }

        val finalInvocation = initialInvocation.copy(
            sourceAfter = sourceAfter,
            outcome = outcome,
            finishedAt = finishedAt
        )
        val finalRecord = InvocationRecord(
            invocation = finalInvocation,
            completed = !canceled,
            eligibleForCheckpoint = eligible,
            ineligibilityReason = reason,
            exitCode = exitCode,
            tasks = taskRecord?.tasks ?: emptyList()
        )
        journalStore.saveInvocation(finalRecord)
        return RunResult(finalRecord, exitCode)
    }

    private fun isGradleCommand(executable: String): Boolean {
        val name = Path.of(executable).fileName.toString().lowercase()
        return name == "gradlew" || name == "gradlew.bat" || name == "gradle"
    }

    private fun augmentGradleCommand(
        command: List<String>,
        journalRoot: Path,
        sessionId: String
    ): List<String> {
        val augmented = command.toMutableList()
        if (augmented.none { it.startsWith("-PagentBuildReuse.journalDir=") }) {
            augmented += "-PagentBuildReuse.journalDir=${journalRoot.toAbsolutePath()}"
        }
        if (augmented.none { it.startsWith("-PagentBuildReuse.sessionId=") }) {
            augmented += "-PagentBuildReuse.sessionId=$sessionId"
        }
        return augmented
    }

    private fun detectToolchain(): ToolchainInfo = ToolchainInfo(
        gradleVersion = "detected-at-runtime",
        javaVersion = System.getProperty("java.version", "unknown"),
        javaVendor = System.getProperty("java.vendor", "unknown"),
        osName = System.getProperty("os.name", "unknown"),
        osArch = System.getProperty("os.arch", "unknown")
    )

    companion object {
        fun extractRequestedTasks(command: List<String>): List<String> {
            val tasks = mutableListOf<String>()
            var skipNext = false
            for (token in command.drop(1)) {
                if (skipNext) {
                    skipNext = false
                    continue
                }
                if (token in setOf("-p", "--project-dir", "-b", "--build-file", "-c", "--settings-file", "--tests", "-x", "--exclude-task", "-I", "--init-script")) {
                    skipNext = true
                    continue
                }
                if (token.startsWith("-")) continue
                tasks += token
            }
            return tasks
        }
    }
}
