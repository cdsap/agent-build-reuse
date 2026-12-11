package io.github.cdsap.agentbuildreuse.cli

import io.github.cdsap.agentbuildreuse.core.identity.WorkingTreeIdentityImpl
import io.github.cdsap.agentbuildreuse.core.json.CanonicalJson
import io.github.cdsap.agentbuildreuse.core.model.SchemaVersions
import kotlinx.serialization.Serializable
import java.io.File
import java.nio.charset.StandardCharsets
import java.nio.file.Files
import java.nio.file.Path
import java.time.Instant

enum class AgentRuntime {
    CODEX,
    CLAUDE_CODE
}

enum class AgentLifecycleEventType {
    SESSION_START,
    POST_TOOL_USE,
    STOP,
    SESSION_END
}

@Serializable
data class AgentCandidateEvent(
    val schemaVersion: Int = SchemaVersions.V1,
    val runtime: String,
    val eventType: String,
    val sessionId: String,
    val treeSha: String?,
    val isFinal: Boolean,
    val recordedAt: String
)

/**
 * Optional adapter for Codex and Claude Code lifecycle hooks.
 *
 * Safety invariant: Agent `Stop` events may record an unfinalized candidate snapshot (`isFinal = false`),
 * but NEVER mark a checkpoint as final or bind a Git commit.
 */
class AgentLifecycleAdapter(
    private val repoDir: File,
    private val stateDir: Path = repoDir.toPath().resolve(".agent-build-reuse")
) {
    private val eventsDir: Path = stateDir.resolve("agent-events")

    fun handleEvent(
        runtime: AgentRuntime,
        eventType: AgentLifecycleEventType,
        sessionId: String
    ): AgentCandidateEvent {
        val treeSha = try {
            WorkingTreeIdentityImpl(repoDir).computeSourceState().gitTreeSha
        } catch (_: Exception) {
            null
        }
        // Stop/turn completion can only record a candidate, NEVER prove finality
        val record = AgentCandidateEvent(
            runtime = runtime.name.lowercase(),
            eventType = eventType.name,
            sessionId = sessionId,
            treeSha = treeSha,
            isFinal = false,
            recordedAt = Instant.now().toString()
        )
        Files.createDirectories(eventsDir)
        val file = eventsDir.resolve("$sessionId.jsonl")
        val line = CanonicalJson.encodeCanonical(AgentCandidateEvent.serializer(), record) + "\n"
        Files.writeString(
            file,
            line,
            StandardCharsets.UTF_8,
            java.nio.file.StandardOpenOption.CREATE,
            java.nio.file.StandardOpenOption.APPEND
        )
        return record
    }

    fun listEvents(sessionId: String): List<AgentCandidateEvent> {
        val file = eventsDir.resolve("$sessionId.jsonl")
        if (!Files.isRegularFile(file)) return emptyList()
        return Files.readAllLines(file, StandardCharsets.UTF_8)
            .filter { it.isNotBlank() }
            .map { CanonicalJson.decodeVersioned(AgentCandidateEvent.serializer(), it, SchemaVersions.V1) }
    }
}
