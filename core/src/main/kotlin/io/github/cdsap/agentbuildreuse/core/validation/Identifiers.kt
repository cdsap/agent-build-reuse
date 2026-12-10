package io.github.cdsap.agentbuildreuse.core.validation

open class AgentBuildReuseException(message: String, cause: Throwable? = null) : RuntimeException(message, cause)

class InvalidNamespaceException(message: String) : AgentBuildReuseException(message)

class InvalidIdentifierException(message: String) : AgentBuildReuseException(message)

class InvalidLogicalPathException(message: String) : AgentBuildReuseException(message)

class UnsupportedSchemaVersionException(
    val foundVersion: Int?,
    val supportedVersion: Int
) : AgentBuildReuseException(
    "Unsupported schemaVersion: $foundVersion (supported: $supportedVersion)"
)

class CorruptedBlobException(message: String, cause: Throwable? = null) : AgentBuildReuseException(message, cause)

class ArtifactConflictException(message: String) : AgentBuildReuseException(message)

class StorageException(message: String, cause: Throwable? = null) : AgentBuildReuseException(message, cause)

object Identifiers {
    private val REPO_ID_REGEX = Regex("^[A-Za-z0-9][A-Za-z0-9._-]{0,63}(/[A-Za-z0-9][A-Za-z0-9._-]{0,63})?$")
    private val NAMESPACE_REGEX = Regex("^[a-z0-9][a-z0-9._-]{0,63}$")
    private val ID_REGEX = Regex("^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$")
    private val GIT_HEX_REGEX = Regex("^[0-9a-f]{40}([0-9a-f]{24})?$")
    private val WINDOWS_DRIVE_REGEX = Regex("^[A-Za-z]:.*")

    fun requireValidRepositoryId(repositoryId: String): String {
        if (repositoryId.isBlank() ||
            repositoryId.contains("..") ||
            repositoryId.contains('\\') ||
            repositoryId.contains('\u0000') ||
            !REPO_ID_REGEX.matches(repositoryId)
        ) {
            throw InvalidIdentifierException("Invalid repositoryId: '$repositoryId'")
        }
        return repositoryId
    }

    fun requireValidNamespace(namespace: String): String {
        if (namespace.isBlank() ||
            namespace.contains("..") ||
            namespace.contains('/') ||
            namespace.contains('\\') ||
            namespace.contains('\u0000') ||
            !NAMESPACE_REGEX.matches(namespace)
        ) {
            throw InvalidNamespaceException("Invalid namespace: '$namespace'")
        }
        return namespace
    }

    fun requireValidId(name: String, value: String): String {
        if (value.isBlank() ||
            value.contains("..") ||
            value.contains('/') ||
            value.contains('\\') ||
            value.contains('\u0000') ||
            !ID_REGEX.matches(value)
        ) {
            throw InvalidIdentifierException("Invalid $name: '$value'")
        }
        return value
    }

    fun requireValidGitObjectId(name: String, value: String): String {
        if (!GIT_HEX_REGEX.matches(value)) {
            throw InvalidIdentifierException("Invalid Git object ID for $name: '$value'")
        }
        return value
    }

    fun requireValidLogicalPath(path: String): String {
        if (path.isBlank() ||
            path.contains('\u0000') ||
            path.contains('\\') ||
            path.startsWith("/") ||
            WINDOWS_DRIVE_REGEX.matches(path)
        ) {
            throw InvalidLogicalPathException("Invalid logical path: '$path'")
        }
        val segments = path.split('/')
        if (segments.any { it.isEmpty() || it == "." || it == ".." }) {
            throw InvalidLogicalPathException("Logical path contains illegal or empty segments: '$path'")
        }
        return path
    }
}
