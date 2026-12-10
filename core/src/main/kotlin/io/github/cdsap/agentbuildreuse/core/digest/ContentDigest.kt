package io.github.cdsap.agentbuildreuse.core.digest

import io.github.cdsap.agentbuildreuse.core.validation.InvalidIdentifierException
import java.io.InputStream
import java.nio.charset.StandardCharsets
import java.nio.file.Files
import java.nio.file.Path
import java.security.MessageDigest
import kotlin.io.path.isRegularFile
import kotlin.io.path.relativeTo

object Digests {
    const val SHA256_PREFIX = "sha256:"
    private val SHA256_REGEX = Regex("^sha256:[0-9a-f]{64}$")
    private const val BUFFER_SIZE = 16 * 1024

    fun isValidSha256(digest: String): Boolean = SHA256_REGEX.matches(digest)

    fun requireValidSha256(digest: String): String {
        if (!isValidSha256(digest)) {
            throw InvalidIdentifierException("Invalid SHA-256 digest: '$digest'")
        }
        return digest
    }

    fun sha256Hex(digest: String): String = requireValidSha256(digest).removePrefix(SHA256_PREFIX)

    fun sha256(bytes: ByteArray): String {
        val md = MessageDigest.getInstance("SHA-256")
        return SHA256_PREFIX + md.digest(bytes).toLowerHex()
    }

    fun sha256(text: String): String = sha256(text.toByteArray(StandardCharsets.UTF_8))

    fun sha256Parts(parts: List<String>): String = sha256(parts.joinToString("\u0000"))

    fun sha256Stream(input: InputStream): Pair<String, Long> {
        val md = MessageDigest.getInstance("SHA-256")
        val buffer = ByteArray(BUFFER_SIZE)
        var totalBytes = 0L
        while (true) {
            val read = input.read(buffer)
            if (read <= 0) break
            md.update(buffer, 0, read)
            totalBytes += read
        }
        return (SHA256_PREFIX + md.digest().toLowerHex()) to totalBytes
    }

    fun sha256File(path: Path): String =
        Files.newInputStream(path).use { sha256Stream(it).first }

    /**
     * Hashes a directory tree strictly using normalized relative paths and file contents.
     * Never incorporates absolute host filesystem paths so identities remain portable across checkouts.
     */
    fun sha256RelativeDirectory(directory: Path): String {
        if (!Files.exists(directory)) {
            return sha256("empty-directory")
        }
        val entries = Files.walk(directory).use { stream ->
            stream
                .filter { it.isRegularFile() }
                .map { file ->
                    val relative = file.relativeTo(directory).toString().replace('\\', '/')
                    "$relative\u0000${sha256File(file).removePrefix(SHA256_PREFIX)}"
                }
                .sorted()
                .toList()
        }
        return sha256Parts(entries)
    }

    private fun ByteArray.toLowerHex(): String {
        val chars = CharArray(size * 2)
        val hex = "0123456789abcdef"
        for (i in indices) {
            val v = this[i].toInt() and 0xFF
            chars[i * 2] = hex[v ushr 4]
            chars[i * 2 + 1] = hex[v and 0x0F]
        }
        return String(chars)
    }
}
