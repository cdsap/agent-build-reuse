package io.github.cdsap.agentbuildreuse.core.storage

import io.github.cdsap.agentbuildreuse.core.model.AgentSession

/**
 * A simple interface for persisting agent sessions.
 */
interface SessionStore {
    /**
     * Saves a session to the store.
     */
    fun saveSession(session: AgentSession)

    /**
     * Loads a session from the store by its ID.
     * Returns null if the session is not found.
     */
    fun loadSession(sessionId: String): AgentSession?

    /**
     * Returns a list of all sessions currently in the store.
     */
    fun listSessions(): List<AgentSession>

    /**
     * Removes a session from the store.
     */
    fun deleteSession(sessionId: String)
}
