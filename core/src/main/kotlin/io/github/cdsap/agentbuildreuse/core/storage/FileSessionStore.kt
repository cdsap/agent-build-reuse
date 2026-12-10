package io.github.cdsap.agentbuildreuse.core.storage

import io.github.cdsap.agentbuildreuse.core.model.AgentSession
import kotlinx.serialization.encodeToString
import kotlinx.serialization.json.Json
import java.io.File
import java.nio.file.Files

/**
 * A filesystem-based implementation of [SessionStore].
 * Sessions are stored as individual JSON files in a directory.
 */
class FileSessionStore(private val baseDir: File) : SessionStore {

    init {
        if (!baseDir.exists()) {
            baseDir.mkdirs()
        }
        if (!baseDir.isDirectory) {
            throw IllegalArgumentException("Path ${baseDir.absolutePath} is not a directory.")
        }
    }

    override fun saveSession(session: AgentSession) {
        val file = getFileForSession(session.sessionId)
        val json = Json.encodeToString(session)
        file.writeText(json)
    }

    override fun loadSession(sessionId: String): AgentSession? {
        val file = getFileForSession(sessionId)
        if (!file.exists()) return null
        return try {
            Json.decodeFromString<AgentSession>(file.readText())
        } catch (e: Exception) {
            null
        }
    }

    override fun listSessions(): List<AgentSession> {
        return baseDir.listFiles { _, name -> name.endsWith(".json") }
            ?.mapNotNull { file ->
                try {
                    Json.decodeFromString<AgentSession>(file.readText())
                } catch (e: Exception) {
                    null
                }
            } ?: emptyList()
    }

    override fun deleteSession(sessionId: String) {
        val file = getFileForSession(sessionId)
        if (file.exists()) {
            file.delete()
        }
    }

    private fun getFileForSession(sessionId: String): File {
        return File(baseDir, "$sessionId.json")
    }
}
