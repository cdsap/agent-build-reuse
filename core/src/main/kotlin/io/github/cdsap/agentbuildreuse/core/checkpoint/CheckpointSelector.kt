package io.github.cdsap.agentbuildreuse.core.checkpoint

import io.github.cdsap.agentbuildreuse.core.journal.InvocationRecord
import io.github.cdsap.agentbuildreuse.core.model.InvocationOutcome
import io.github.cdsap.agentbuildreuse.core.model.SourceState

enum class CandidateRejectionReason {
    NO_ELIGIBLE_INVOCATIONS,
    STALE_SOURCE,
    INVALIDATED_BY_LATER_FAILURE,
    MISSING_REQUIRED_TASKS
}

data class CandidateSelectionResult(
    val eligible: Boolean,
    val selectedInvocations: List<InvocationRecord> = emptyList(),
    val coveredTasks: Set<String> = emptySet(),
    val missingTasks: Set<String> = emptySet(),
    val rejectionReason: CandidateRejectionReason? = null,
    val detail: String = ""
)

/**
 * Selects eligible checkpoint candidate invocations for an exact [SourceState] and required task set.
 *
 * Rules:
 * - Only invocations whose `sourceBefore` AND `sourceAfter` match [targetSource] exactly are considered.
 * - Multiple valid invocations at the same unchanged source state may combine to satisfy [requiredTasks].
 * - Conservative failure invalidation: any failed/canceled/incomplete invocation at [targetSource]
 *   invalidates earlier invocations at that source; fresh passing invocations after the last failure are required.
 */
class CheckpointSelector {

    fun selectCandidate(
        invocations: List<InvocationRecord>,
        targetSource: SourceState,
        requiredTasks: Set<String>
    ): CandidateSelectionResult {
        if (invocations.isEmpty()) {
            return CandidateSelectionResult(
                eligible = false,
                missingTasks = requiredTasks,
                rejectionReason = CandidateRejectionReason.NO_ELIGIBLE_INVOCATIONS,
                detail = "No invocations recorded in session"
            )
        }

        val ordered = invocations.sortedBy { it.invocation.sequence }
        val matchingSource = ordered.filter { rec ->
            matchesSource(rec.invocation.sourceBefore, targetSource) &&
                rec.invocation.sourceAfter != null &&
                matchesSource(rec.invocation.sourceAfter, targetSource)
        }

        if (matchingSource.isEmpty()) {
            return CandidateSelectionResult(
                eligible = false,
                missingTasks = requiredTasks,
                rejectionReason = CandidateRejectionReason.STALE_SOURCE,
                detail = "No invocation matches final source tree ${targetSource.gitTreeSha}"
            )
        }

        // Conservative failure invalidation: find the highest sequence of any failed/canceled/incomplete run at this source
        val lastFailureSeq = matchingSource
            .filter { !it.eligibleForCheckpoint || it.invocation.outcome != InvocationOutcome.SUCCEEDED }
            .maxOfOrNull { it.invocation.sequence } ?: Long.MIN_VALUE

        val validAfterFailure = matchingSource.filter {
            it.invocation.sequence > lastFailureSeq &&
                it.eligibleForCheckpoint &&
                it.invocation.outcome == InvocationOutcome.SUCCEEDED
        }

        if (validAfterFailure.isEmpty()) {
            return CandidateSelectionResult(
                eligible = false,
                missingTasks = requiredTasks,
                rejectionReason = CandidateRejectionReason.INVALIDATED_BY_LATER_FAILURE,
                detail = "Earlier validations at tree ${targetSource.gitTreeSha} were invalidated by failure at sequence $lastFailureSeq"
            )
        }

        val coveredTasks = validAfterFailure.flatMap { rec ->
            rec.invocation.requestedTasks + rec.tasks.map { it.taskPath }
        }.toSet()

        val missing = requiredTasks.filter { req -> !isTaskCovered(req, coveredTasks) }.toSet()
        if (missing.isNotEmpty()) {
            return CandidateSelectionResult(
                eligible = false,
                selectedInvocations = validAfterFailure,
                coveredTasks = coveredTasks,
                missingTasks = missing,
                rejectionReason = CandidateRejectionReason.MISSING_REQUIRED_TASKS,
                detail = "Missing required task coverage: ${missing.sorted().joinToString(", ")}"
            )
        }

        return CandidateSelectionResult(
            eligible = true,
            selectedInvocations = validAfterFailure,
            coveredTasks = coveredTasks,
            missingTasks = emptySet(),
            rejectionReason = null,
            detail = "Selected ${validAfterFailure.size} invocation(s) covering ${requiredTasks.size} required task(s)"
        )
    }

    private fun matchesSource(actual: SourceState, target: SourceState): Boolean =
        actual.gitTreeSha != null &&
            actual.gitTreeSha == target.gitTreeSha &&
            actual.externalInputsDigest == target.externalInputsDigest

    private fun isTaskCovered(required: String, covered: Set<String>): Boolean {
        if (required in covered) return true
        val normalized = if (required.startsWith(":")) required else ":$required"
        return normalized in covered || covered.any { it.endsWith(":${required.removePrefix(":")}") }
    }
}
