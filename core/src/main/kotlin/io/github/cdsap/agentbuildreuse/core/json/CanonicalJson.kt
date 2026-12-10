package io.github.cdsap.agentbuildreuse.core.json

import io.github.cdsap.agentbuildreuse.core.digest.Digests
import io.github.cdsap.agentbuildreuse.core.model.SchemaVersions
import io.github.cdsap.agentbuildreuse.core.validation.StorageException
import io.github.cdsap.agentbuildreuse.core.validation.UnsupportedSchemaVersionException
import kotlinx.serialization.DeserializationStrategy
import kotlinx.serialization.SerializationStrategy
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.intOrNull

object CanonicalJson {
    val strictJson: Json = Json {
        encodeDefaults = true
        ignoreUnknownKeys = false
        prettyPrint = false
        isLenient = false
    }

    fun canonicalize(element: JsonElement): JsonElement = when (element) {
        is JsonObject -> JsonObject(
            element.entries
                .sortedBy { it.key }
                .associate { (key, value) -> key to canonicalize(value) }
        )
        is JsonArray -> JsonArray(element.map { canonicalize(it) })
        else -> element
    }

    fun <T> encodeCanonical(serializer: SerializationStrategy<T>, value: T): String {
        val element = strictJson.encodeToJsonElement(serializer, value)
        val canonical = canonicalize(element)
        return strictJson.encodeToString(JsonElement.serializer(), canonical)
    }

    fun <T> manifestDigest(serializer: SerializationStrategy<T>, value: T): String =
        Digests.sha256(encodeCanonical(serializer, value))

    fun <T> decodeVersioned(
        deserializer: DeserializationStrategy<T>,
        jsonText: String,
        expectedSchemaVersion: Int = SchemaVersions.V1
    ): T {
        val element = try {
            strictJson.parseToJsonElement(jsonText)
        } catch (e: Exception) {
            throw StorageException("Malformed JSON payload", e)
        }
        val obj = element as? JsonObject
            ?: throw StorageException("Expected top-level JSON object")
        val versionPrimitive = obj["schemaVersion"] as? JsonPrimitive
        val foundVersion = versionPrimitive?.intOrNull
        if (foundVersion != expectedSchemaVersion) {
            throw UnsupportedSchemaVersionException(foundVersion, expectedSchemaVersion)
        }
        return try {
            strictJson.decodeFromJsonElement(deserializer, obj)
        } catch (e: Exception) {
            throw StorageException("Failed to decode version $expectedSchemaVersion manifest", e)
        }
    }

    fun fingerprintOfMap(values: Map<String, String>): String {
        val sorted = values.entries.sortedBy { it.key }
        val payload = sorted.joinToString("\u0000") { "${it.key}=${it.value}" }
        return Digests.sha256(payload)
    }
}
