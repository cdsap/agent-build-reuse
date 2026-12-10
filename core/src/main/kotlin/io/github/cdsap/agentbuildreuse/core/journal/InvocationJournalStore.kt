package io.github.cdsap.agentbuildreuse.core.journal

import io.github.cdsap.agentbuildreuse.core.json.CanonicalJson
import io.github.cdsap.agentbuildreuse.core.model.BuildInvocation
import io.github.cdsap.agentbuildreuse.core.model.CacheOrigin
import io.github.cdsap.agentbuildreuse.core.model.SchemaVersions
import io.github.cdsap.agentbuildreuse.core.model.TaskExecution
import io.github.cdsap.agentbuildreuse.core.validation.Identifiers
import kotlinx.serialization.Serializable
import java.nio.charset.StandardCharsets
import java.nio.file.AtomicMoveNotSupportedException
import java.nio.file.Files
import java.nio.file.Path
import java.nio.file.StandardCopyOption
import java.util.Locale

@Serializable
data class TaskJournalRecord(
    val schemaVersion: Int = SchemaVersions.V1,
    val invocationId: String,
    val sessionId: String,
    val buildIdentity: String,
    val tasks: List<TaskExecution>,
    val recordedAt: String,
    val buildFinishedCleanly: Boolean,
    val anyTaskFailed: Boolean
)

@Serializable
data class InvocationRecord(
    val schemaVersion: Int = SchemaVersions.V1,
    val invocation: BuildInvocation,
    val completed: Boolean,
    val eligibleForCheckpoint: Boolean,
    val ineligibilityReason: String? = null,
    val exitCode: Int? = null,
    val tasks: List<TaskExecution> = emptyList()
)

@Serializable
data class ActiveInvocationPointer(
    val schemaVersion: Int = SchemaVersions.V1,
    val sessionId: String,
    val invocationId: String,
    val createdAt: String
)

@Serializable
data class CacheServiceEvent(
    val schemaVersion: Int = SchemaVersions.V1,
    val invocationId: String,
    val sessionId: String,
    val nativeKey: String,
    val operation: String,
    val origin: CacheOrigin,
    val hit: Boolean,
    val sizeBytes: Long = 0,
    val payloadDigest: String? = null,
    val timestamp: String
)

object ArgumentRedactor {
    private val SENSITIVE_KEYWORDS = listOf(
        "password", "passwd", "pwd", "token", "secret", "apikey", "api_key",
        "api-key", "auth", "authorization", "credential", "bearer", "signing", "privatekey"
    )
    private val URL_CREDS_REGEX = Regex("(https?://)([^/@\\s:]+):([^/@\\s]+)@")

    fun redact(args: List<String>): List<String> {
        val result = mutableListOf<String>()
        var redactNext = false
        for (arg in args) {
            if (redactNext) {
                result += "<REDACTED>"
                redactNext = false
                continue
            }
            val eqIdx = arg.indexOf('=')
            if (eqIdx > 0) {
                val keyPart = arg.substring(0, eqIdx)
                val valPart = arg.substring(eqIdx + 1)
                if (isSensitiveKey(keyPart)) {
                    result += "$keyPart=<REDACTED>"
                } else {
                    result += "$keyPart=${redactUrlCredentials(valPart)}"
                }
            } else if (isSensitiveFlag(arg)) {
                result += arg
                redactNext = true
            } else {
                result += redactUrlCredentials(arg)
            }
        }
        return result
    }

    private fun isSensitiveKey(key: String): Boolean {
        val lower = key.lowercase(Locale.US)
        return SENSITIVE_KEYWORDS.any { lower.contains(it) }
    }

    private fun isSensitiveFlag(flag: String): Boolean {
        if (!flag.startsWith("-")) return false
        return isSensitiveKey(flag)
    }

    private fun redactUrlCredentials(value: String): String =
        URL_CREDS_REGEX.replace(value, "$1<REDACTED>:<REDACTED>@")
}

class FileInvocationJournalStore(
    private val journalRoot: Path
) {
    fun sessionDir(sessionId: String): Path {
        Identifiers.requireValidId("sessionId", sessionId)
        return journalRoot.resolve("sessions").resolve(sessionId)
    }

    fun nextSequence(sessionId: String): Long {
        val invDir = sessionDir(sessionId).resolve("invocations")
        if (!Files.isDirectory(invDir)) return 1L
        val maxExisting = Files.list(invDir).use { stream ->
            stream
                .filter { it.fileName.toString().endsWith(".json") }
                .map { path ->
                    path.fileName.toString().substringBefore('-').toLongOrNull() ?: 0L
                }
                .max(Long::compareTo)
                .orElse(0L)
        }
        return maxExisting + 1L
    }

    fun writeActiveInvocation(pointer: ActiveInvocationPointer) {
        Identifiers.requireValidId("sessionId", pointer.sessionId)
        Identifiers.requireValidId("invocationId", pointer.invocationId)
        val path = activeInvocationPath(pointer.sessionId)
        Files.createDirectories(path.parent)
        writeAtomically(path, CanonicalJson.encodeCanonical(ActiveInvocationPointer.serializer(), pointer))
    }

    fun readActiveInvocation(sessionId: String): ActiveInvocationPointer? {
        Identifiers.requireValidId("sessionId", sessionId)
        val path = activeInvocationPath(sessionId)
        if (!Files.isRegularFile(path)) return null
        return try {
            CanonicalJson.decodeVersioned(
                ActiveInvocationPointer.serializer(),
                Files.readString(path, StandardCharsets.UTF_8),
                SchemaVersions.V1
            )
        } catch (_: Exception) {
            null
        }
    }

    fun clearActiveInvocation(sessionId: String) {
        Identifiers.requireValidId("sessionId", sessionId)
        Files.deleteIfExists(activeInvocationPath(sessionId))
    }

    fun writeTaskJournal(record: TaskJournalRecord): Path {
        Identifiers.requireValidId("sessionId", record.sessionId)
        Identifiers.requireValidId("invocationId", record.invocationId)
        val path = taskJournalPath(record.sessionId, record.invocationId)
        Files.createDirectories(path.parent)
        writeAtomically(path, CanonicalJson.encodeCanonical(TaskJournalRecord.serializer(), record))
        return path
    }

    fun readTaskJournal(sessionId: String, invocationId: String): TaskJournalRecord? {
        Identifiers.requireValidId("sessionId", sessionId)
        Identifiers.requireValidId("invocationId", invocationId)
        val path = taskJournalPath(sessionId, invocationId)
        if (!Files.isRegularFile(path)) return null
        return CanonicalJson.decodeVersioned(
            TaskJournalRecord.serializer(),
            Files.readString(path, StandardCharsets.UTF_8),
            SchemaVersions.V1
        )
    }

    fun listTaskJournals(sessionId: String): List<TaskJournalRecord> {
        val dir = sessionDir(sessionId).resolve("tasks")
        if (!Files.isDirectory(dir)) return emptyList()
        return Files.list(dir).use { stream ->
            stream
                .filter { it.fileName.toString().endsWith(".json") }
                .sorted()
                .map { path ->
                    CanonicalJson.decodeVersioned(
                        TaskJournalRecord.serializer(),
                        Files.readString(path, StandardCharsets.UTF_8),
                        SchemaVersions.V1
                    )
                }
                .toList()
        }
    }

    fun saveInvocation(record: InvocationRecord): Path {
        val inv = record.invocation
        Identifiers.requireValidId("sessionId", inv.sessionId)
        Identifiers.requireValidId("invocationId", inv.invocationId)
        val path = invocationPath(inv.sessionId, inv.sequence, inv.invocationId)
        Files.createDirectories(path.parent)
        writeAtomically(path, CanonicalJson.encodeCanonical(InvocationRecord.serializer(), record))
        return path
    }

    fun listInvocations(sessionId: String): List<InvocationRecord> {
        val dir = sessionDir(sessionId).resolve("invocations")
        if (!Files.isDirectory(dir)) return emptyList()
        return Files.list(dir).use { stream ->
            stream
                .filter { it.fileName.toString().endsWith(".json") }
                .map { path ->
                    CanonicalJson.decodeVersioned(
                        InvocationRecord.serializer(),
                        Files.readString(path, StandardCharsets.UTF_8),
                        SchemaVersions.V1
                    )
                }
                .toList()
                .sortedBy { it.invocation.sequence }
        }
    }

    fun appendCacheEvent(event: CacheServiceEvent) {
        Identifiers.requireValidId("sessionId", event.sessionId)
        Identifiers.requireValidId("invocationId", event.invocationId)
        val dir = sessionDir(event.sessionId).resolve("cache-events")
        Files.createDirectories(dir)
        val line = CanonicalJson.encodeCanonical(CacheServiceEvent.serializer(), event) + "\n"
        val file = dir.resolve("${event.invocationId}.jsonl")
        synchronized(this) {
            Files.writeString(
                file,
                line,
                StandardCharsets.UTF_8,
                java.nio.file.StandardOpenOption.CREATE,
                java.nio.file.StandardOpenOption.APPEND
            )
        }
    }

    fun readCacheEvents(sessionId: String, invocationId: String? = null): List<CacheServiceEvent> {
        val dir = sessionDir(sessionId).resolve("cache-events")
        if (!Files.isDirectory(dir)) return emptyList()
        val files = if (invocationId != null) {
            Identifiers.requireValidId("invocationId", invocationId)
            val f = dir.resolve("$invocationId.jsonl")
            if (Files.isRegularFile(f)) listOf(f) else emptyList()
        } else {
            Files.list(dir).use { stream ->
                stream.filter { it.fileName.toString().endsWith(".jsonl") }.sorted().toList()
            }
        }
        return files.flatMap { file ->
            Files.readAllLines(file, StandardCharsets.UTF_8)
                .filter { it.isNotBlank() }
                .map { line ->
                    CanonicalJson.decodeVersioned(CacheServiceEvent.serializer(), line, SchemaVersions.V1)
                }
        }
    }

    private fun activeInvocationPath(sessionId: String): Path =
        sessionDir(sessionId).resolve("active-invocation.json")

    private fun taskJournalPath(sessionId: String, invocationId: String): Path =
        sessionDir(sessionId).resolve("tasks").resolve("$invocationId.json")

    private fun invocationPath(sessionId: String, sequence: Long, invocationId: String): Path =
        sessionDir(sessionId)
            .resolve("invocations")
            .resolve("%06d-%s.json".format(sequence, invocationId))

    private fun writeAtomically(target: Path, content: String) {
        val temp = Files.createTempFile(target.parent, ".tmp-", ".part")
        try {
            Files.writeString(temp, content, StandardCharsets.UTF_8)
            try {
                Files.move(temp, target, StandardCopyOption.ATOMIC_MOVE, StandardCopyOption.REPLACE_EXISTING)
            } catch (_: AtomicMoveNotSupportedException) {
                Files.move(temp, target, StandardCopyOption.REPLACE_EXISTING)
            }
        } finally {
            Files.deleteIfExists(temp)
        }
    }
}
