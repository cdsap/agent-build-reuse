package io.github.cdsap.agentbuildreuse.gradle

import io.github.cdsap.agentbuildreuse.core.journal.FileInvocationJournalStore
import io.github.cdsap.agentbuildreuse.core.journal.TaskJournalRecord
import io.github.cdsap.agentbuildreuse.core.model.TaskExecution
import io.github.cdsap.agentbuildreuse.core.model.TaskOutcome
import org.gradle.api.provider.Property
import org.gradle.api.services.BuildService
import org.gradle.api.services.BuildServiceParameters
import org.gradle.tooling.events.FinishEvent
import org.gradle.tooling.events.OperationCompletionListener
import org.gradle.tooling.events.task.TaskFailureResult
import org.gradle.tooling.events.task.TaskFinishEvent
import org.gradle.tooling.events.task.TaskSkippedResult
import org.gradle.tooling.events.task.TaskSuccessResult
import java.nio.file.Path
import java.time.Instant
import java.util.UUID
import java.util.concurrent.ConcurrentLinkedQueue
import java.util.concurrent.atomic.AtomicBoolean

/**
 * Configuration-Cache-safe shared BuildService capturing task completion outcomes per invocation.
 *
 * Notice that `invocationId` is intentionally NOT a BuildServiceParameter: Gradle creates a fresh
 * BuildService instance for each build even when Configuration Cache is reused. Resolving the
 * active invocation ID at execution time preserves CC reuse while guaranteeing distinct invocation IDs.
 */
abstract class InvocationJournalBuildService :
    BuildService<InvocationJournalBuildService.Params>,
    OperationCompletionListener,
    AutoCloseable {

    interface Params : BuildServiceParameters {
        val journalDir: Property<String>
        val sessionId: Property<String>
        val buildIdentity: Property<String>
    }

    private val tasks = ConcurrentLinkedQueue<TaskExecution>()
    private val anyFailed = AtomicBoolean(false)
    private val invocationId: String by lazy { resolveInvocationId() }

    private fun resolveInvocationId(): String {
        val journalPath = Path.of(parameters.journalDir.get())
        val sessionId = parameters.sessionId.get()
        val store = FileInvocationJournalStore(journalPath)
        val pointer = store.readActiveInvocation(sessionId)
        return pointer?.invocationId ?: "gradle-${UUID.randomUUID()}"
    }

    override fun onFinish(event: FinishEvent) {
        if (event !is TaskFinishEvent) return
        val result = event.result
        val outcome = mapOutcome(result)
        if (outcome == TaskOutcome.FAILED) {
            anyFailed.set(true)
        }
        val durationMs = (result.endTime - result.startTime).coerceAtLeast(0L)
        tasks.add(
            TaskExecution(
                invocationId = invocationId,
                buildIdentity = parameters.buildIdentity.get(),
                taskPath = event.descriptor.taskPath,
                outcome = outcome,
                durationMs = durationMs,
                nativeCacheKey = null,
                outputs = emptyList()
            )
        )
    }

    override fun close() {
        val journalPath = Path.of(parameters.journalDir.get())
        val sessionId = parameters.sessionId.get()
        val store = FileInvocationJournalStore(journalPath)
        val recordedTasks = tasks.toList().sortedBy { it.taskPath }
        val record = TaskJournalRecord(
            invocationId = invocationId,
            sessionId = sessionId,
            buildIdentity = parameters.buildIdentity.get(),
            tasks = recordedTasks,
            recordedAt = Instant.now().toString(),
            buildFinishedCleanly = true,
            anyTaskFailed = anyFailed.get()
        )
        store.writeTaskJournal(record)
    }

    companion object {
        internal fun mapOutcome(result: org.gradle.tooling.events.task.TaskOperationResult): TaskOutcome = when (result) {
            is TaskFailureResult -> TaskOutcome.FAILED
            is TaskSkippedResult -> when (result.skipMessage) {
                "UP-TO-DATE" -> TaskOutcome.UP_TO_DATE
                "FROM-CACHE" -> TaskOutcome.FROM_CACHE
                "NO-SOURCE" -> TaskOutcome.NO_SOURCE
                else -> TaskOutcome.SKIPPED
            }
            is TaskSuccessResult -> when {
                result.isFromCache -> TaskOutcome.FROM_CACHE
                result.isUpToDate -> TaskOutcome.UP_TO_DATE
                else -> TaskOutcome.EXECUTED
            }
            else -> TaskOutcome.UNKNOWN
        }
    }
}
