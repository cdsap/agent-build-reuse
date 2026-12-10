package io.github.cdsap.agentbuildreuse.core.session

import io.github.cdsap.agentbuildreuse.core.model.AgentSession
import io.github.cdsap.agentbuildreuse.core.storage.SessionStore
import java.time.Instant
import java.util.*

/**
 * A service for managing the lifecycle of agent sessions.
 * It coordinates session creation, state persistence, and retrieval.
 */
class SessionJournal(private val sessionStore: SessionStore) {

    /**
     * Starts a new agent session for a specific working tree.
     *
     * @param repositoryId The ID of the repository.
     * @param worktreeId The unique identifier for the current working directory/tree.
     * @param baseCommitSha The commit SHA that the session started from.
     * @param sourceState The state of the source files at the start of the session.
     * @return The newly created [AgentSession].
     */
    fun startSession(
        repositoryId: String,
        worktreeId: String,
        baseCommitSha: String,
        sourceState: io.github.cdsap.agentbuildreuse.core.model.SourceState
    ): AgentSession {
        val sessionId = UUID.randomUUID().toString()
        val session = AgentSession(
            repositoryId = repositoryId,
            namespace = "default",
            sessionId = sessionId,
            worktreeId = worktreeId,
            baseCommitSha = baseCommitSha,
            sourceState = sourceState,
            createdAt = Instant.now().toString()
        )

        sessionStore.saveSession(session)
        return session
    }

    /**
     * Ends an active session.
     *
     * @param sessionId The ID of the session to end.
     */
    fun endSession(sessionId: String) {
        val session = sessionStore.loadSession(sessionId) ?: return
        
        val endedSession = session.copy(
            finishedAt = Instant.now().toString()
        )
        
        sessionStore.saveSession(endedSession)
    }

    /**
     * Retrieves the most recent session for a given repository.
     */
    fun getLatestSession(repositoryId: String): AgentSession? {
        return sessionStore.listSessions()
            .filter { it.repositoryId == repositoryId }
            .maxByOrNull { it.createdAt }
    }

    /**
     * Returns all sessions associated with a repository.
     */
    fun getSessions(repositoryId: String): List<AgentSession> {
        return sessionStore.listSessions().filter { it.repositoryId == repositoryId }
    }
}
