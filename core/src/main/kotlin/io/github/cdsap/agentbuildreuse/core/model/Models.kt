package io.github.cdsap.agentbuildreuse.core.model

import kotlinx.serialization.Serializable

object SchemaVersions {
    const val V1: Int = 1
}

@Serializable
data class AgentSession(
    val schemaVersion: Int = SchemaVersions.V1,
    val repositoryId: String,
    val namespace: String = "default",
    val sessionId: String,
    val worktreeId: String,
    val baseCommitSha: String,
    val sourceState: SourceState,
    val createdAt: String,
    val finishedAt: String? = null
)

@Serializable
enum class UntrackedPolicy {
    EXCLUDE,
    ALLOWLISTED,
    INCLUDE_ALL
}

@Serializable
data class SourceState(
    val schemaVersion: Int = SchemaVersions.V1,
    val gitTreeSha: String? = null,
    val headCommitSha: String? = null,
    val externalInputsDigest: String,
    val externalInputKeys: List<String> = emptyList(),
    val untrackedPolicy: UntrackedPolicy = UntrackedPolicy.EXCLUDE,
    val hasStagedChanges: Boolean = false,
    val hasUnstagedChanges: Boolean = false,
    val hasUntrackedFiles: Boolean = false
)

@Serializable
enum class InvocationOutcome {
    SUCCEEDED,
    FAILED,
    CANCELED,
    INCOMPLETE
}

@Serializable
data class ToolchainInfo(
    val gradleVersion: String,
    val javaVersion: String,
    val javaVendor: String,
    val osName: String,
    val osArch: String,
    val pluginVersions: Map<String, String> = emptyMap()
)

@Serializable
data class BuildInvocation(
    val schemaVersion: Int = SchemaVersions.V1,
    val invocationId: String,
    val sessionId: String,
    val sequence: Long,
    val sourceBefore: SourceState,
    val sourceAfter: SourceState? = null,
    val requestedTasks: List<String>,
    val redactedArguments: List<String> = emptyList(),
    val toolchain: ToolchainInfo,
    val outcome: InvocationOutcome,
    val startedAt: String,
    val finishedAt: String? = null
)

@Serializable
enum class TaskOutcome {
    EXECUTED,
    UP_TO_DATE,
    FROM_CACHE,
    NO_SOURCE,
    SKIPPED,
    FAILED,
    UNKNOWN
}

@Serializable
data class TaskOutputMetadata(
    val logicalPath: String,
    val digest: String? = null,
    val sizeBytes: Long? = null,
    val provenance: String = "observed"
)

@Serializable
data class TaskExecution(
    val schemaVersion: Int = SchemaVersions.V1,
    val invocationId: String,
    val buildIdentity: String,
    val taskPath: String,
    val outcome: TaskOutcome,
    val durationMs: Long,
    val nativeCacheKey: String? = null,
    val outputs: List<TaskOutputMetadata> = emptyList()
)

@Serializable
enum class CacheOrigin {
    LOCAL_AGENT,
    UPSTREAM_REMOTE,
    STAGING_LOCAL,
    UNKNOWN
}

@Serializable
data class CacheEntry(
    val schemaVersion: Int = SchemaVersions.V1,
    val nativeKey: String,
    val payloadDigest: String,
    val sizeBytes: Long,
    val origin: CacheOrigin,
    val invocationId: String,
    val stagingLocation: String? = null
)

@Serializable
enum class StateArtifactKind {
    OUTPUT_ARCHIVE,
    INCREMENTAL_HISTORY_ARCHIVE,
    LOCAL_STATE_ARCHIVE,
    METADATA
}

@Serializable
data class CompatibilityRequirements(
    val gradleVersion: String,
    val javaMajorVersion: String,
    val javaVendor: String,
    val osFamily: String,
    val osArch: String,
    val requiresSameWorkspacePath: Boolean = false,
    val workspacePathDigest: String? = null,
    val pluginVersions: Map<String, String> = emptyMap(),
    val extraEnvironmentDigest: String? = null
)

@Serializable
data class StateArtifact(
    val schemaVersion: Int = SchemaVersions.V1,
    val kind: StateArtifactKind,
    val profile: String,
    val logicalPath: String,
    val blobDigest: String,
    val sizeBytes: Long,
    val compatibility: CompatibilityRequirements
)

@Serializable
data class TrustPolicy(
    val producerType: String = "trusted-agent",
    val producerIdentity: String,
    val allowIncrementalHistory: Boolean = false,
    val allowTestEvidenceReuse: Boolean = false
)

@Serializable
data class Checkpoint(
    val schemaVersion: Int = SchemaVersions.V1,
    val checkpointId: String,
    val repositoryId: String,
    val namespace: String = "default",
    val sourceState: SourceState,
    val selectedInvocationIds: List<String>,
    val requestedTaskCoverage: List<String>,
    val cacheEntries: List<CacheEntry> = emptyList(),
    val stateArtifacts: List<StateArtifact> = emptyList(),
    val trustPolicy: TrustPolicy,
    val createdAt: String
)

@Serializable
data class CommitBinding(
    val schemaVersion: Int = SchemaVersions.V1,
    val repositoryId: String,
    val namespace: String = "default",
    val commitSha: String,
    val treeSha: String,
    val checkpointId: String,
    val checkpointDigest: String,
    val revision: Long = 1,
    val publishedAt: String
)
