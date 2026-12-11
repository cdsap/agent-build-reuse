package io.github.cdsap.agentbuildreuse.projectstate

import io.github.cdsap.agentbuildreuse.core.model.CompatibilityRequirements
import io.github.cdsap.agentbuildreuse.core.model.StateArtifact
import java.nio.file.Path

enum class ProjectStateProfile(val id: String) {
    OUTPUTS_ONLY("outputs-only"),
    INCREMENTAL_EXPERIMENTAL("incremental-experimental")
}

data class CaptureRequest(
    val workspaceDir: Path,
    val profile: ProjectStateProfile,
    val compatibility: CompatibilityRequirements,
    val allowedLogicalPaths: List<String>,
    val requireQuiescedHistory: Boolean = true,
    val includeKotlinIncrementalCachesInOutputsOnly: Boolean = false
)

data class RestoreRequest(
    val workspaceDir: Path,
    val artifacts: List<StateArtifact>,
    val currentCompatibility: CompatibilityRequirements,
    val allowExperimentalHistory: Boolean = false
)

data class RestoreOutcome(
    val restoredArtifacts: List<StateArtifact>,
    val declinedReasons: Map<String, String>
)

interface ProjectStateCaptureAdapter {
    fun capture(request: CaptureRequest): List<StateArtifact>
}

interface ProjectStateRestoreAdapter {
    fun restore(request: RestoreRequest): RestoreOutcome
}
