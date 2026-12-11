package io.github.cdsap.agentbuildreuse.core.checkpoint

import io.github.cdsap.agentbuildreuse.core.model.CacheOrigin
import io.github.cdsap.agentbuildreuse.core.model.SchemaVersions
import kotlinx.serialization.Serializable

@Serializable
data class TaskKeyObservation(
    val schemaVersion: Int = SchemaVersions.V1,
    val taskPath: String,
    val nativeKey: String,
    val origin: CacheOrigin,
    val invocationSequence: Long,
    val sourceTreeSha: String,
    val provenance: String
)

enum class OptimizedSelectionStatus {
    COMPLETE_KEY_COVERAGE,
    FALLBACK_TO_FRESH_VALIDATION
}

data class OptimizedPromotionDecision(
    val status: OptimizedSelectionStatus,
    val selectedKeys: Set<String> = emptySet(),
    val unattributedTasks: Set<String> = emptySet(),
    val reason: String
)

/**
 * Version-gated prototype for task-to-native-cache-key attribution (ABR-11).
 *
 * Safety invariant:
 * - Only operates on explicitly supported Gradle versions where build-operation key attribution is verified.
 * - Never fabricates or infers cache keys from task paths or iteration IDs.
 * - If ANY required task (including UP-TO-DATE tasks, transforms, or included-build tasks) lacks a verified
 *   key observation, conservatively returns [OptimizedSelectionStatus.FALLBACK_TO_FRESH_VALIDATION] so ABR-06's
 *   correctness-first baseline handles promotion.
 */
class VersionGatedKeyAttributionSelector(
    private val supportedGradleVersions: Set<String> = setOf("9.7.1")
) {
    fun selectKeysOrFallback(
        gradleVersion: String,
        requiredTasks: Set<String>,
        observations: List<TaskKeyObservation>,
        hasIncludedBuildsOrTransformsWithoutTelemetry: Boolean = false
    ): OptimizedPromotionDecision {
        if (gradleVersion !in supportedGradleVersions) {
            return OptimizedPromotionDecision(
                status = OptimizedSelectionStatus.FALLBACK_TO_FRESH_VALIDATION,
                unattributedTasks = requiredTasks,
                reason = "UNSUPPORTED_GRADLE_VERSION:$gradleVersion"
            )
        }
        if (hasIncludedBuildsOrTransformsWithoutTelemetry) {
            return OptimizedPromotionDecision(
                status = OptimizedSelectionStatus.FALLBACK_TO_FRESH_VALIDATION,
                unattributedTasks = requiredTasks,
                reason = "INCOMPLETE_TELEMETRY_INCLUDED_BUILD_OR_TRANSFORM"
            )
        }

        // Maintain latest verified observation per task path (preserving earlier UP-TO-DATE tasks' keys)
        val latestByTask = observations
            .sortedBy { it.invocationSequence }
            .associateBy { it.taskPath }

        val missing = requiredTasks.filter { it !in latestByTask }.toSet()
        if (missing.isNotEmpty()) {
            return OptimizedPromotionDecision(
                status = OptimizedSelectionStatus.FALLBACK_TO_FRESH_VALIDATION,
                unattributedTasks = missing,
                reason = "UNATTRIBUTED_REQUIRED_TASKS:${missing.sorted().joinToString(",")}"
            )
        }

        val keys = requiredTasks
            .mapNotNull { latestByTask[it] }
            .filter { it.origin == CacheOrigin.LOCAL_AGENT || it.origin == CacheOrigin.STAGING_LOCAL }
            .map { it.nativeKey }
            .toSet()

        return OptimizedPromotionDecision(
            status = OptimizedSelectionStatus.COMPLETE_KEY_COVERAGE,
            selectedKeys = keys,
            reason = "ATTRIBUTED_${requiredTasks.size}_TASKS_${keys.size}_LOCAL_KEYS"
        )
    }
}
