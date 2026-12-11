package io.github.cdsap.agentbuildreuse.core.remote

import io.github.cdsap.agentbuildreuse.core.digest.Digests
import io.github.cdsap.agentbuildreuse.core.json.CanonicalJson
import io.github.cdsap.agentbuildreuse.core.model.Checkpoint
import io.github.cdsap.agentbuildreuse.core.model.CommitBinding
import io.github.cdsap.agentbuildreuse.core.model.SchemaVersions
import io.github.cdsap.agentbuildreuse.core.storage.BatchBlobPresenceStore
import io.github.cdsap.agentbuildreuse.core.storage.BatchMissingRequest
import io.github.cdsap.agentbuildreuse.core.storage.BatchMissingResponse
import io.github.cdsap.agentbuildreuse.core.storage.BlobRef
import io.github.cdsap.agentbuildreuse.core.storage.BlobStore
import io.github.cdsap.agentbuildreuse.core.storage.CheckpointLookup
import io.github.cdsap.agentbuildreuse.core.storage.ManifestStore
import io.github.cdsap.agentbuildreuse.core.validation.AgentBuildReuseException
import io.github.cdsap.agentbuildreuse.core.validation.ArtifactConflictException
import io.github.cdsap.agentbuildreuse.core.validation.CorruptedBlobException
import io.github.cdsap.agentbuildreuse.core.validation.Identifiers
import io.github.cdsap.agentbuildreuse.core.validation.StorageException
import java.io.ByteArrayOutputStream
import java.io.InputStream
import java.net.URI
import java.net.http.HttpClient
import java.net.http.HttpRequest
import java.net.http.HttpResponse
import java.nio.charset.StandardCharsets
import java.security.MessageDigest
import java.time.Duration
import javax.crypto.Mac
import javax.crypto.spec.SecretKeySpec

class UnauthorizedStoreAccessException(message: String) : AgentBuildReuseException(message)

class UntrustedManifestException(message: String) : AgentBuildReuseException(message)

class IncompleteCheckpointException(message: String) : AgentBuildReuseException(message)

object ManifestSigner {
    const val HEADER_NAME: String = "X-ABR-Signature"
    const val PREFIX: String = "hmac-sha256:"

    fun sign(secret: String, repositoryId: String, namespace: String, payloadBytes: ByteArray): String {
        val mac = Mac.getInstance("HmacSHA256")
        mac.init(SecretKeySpec(secret.toByteArray(StandardCharsets.UTF_8), "HmacSHA256"))
        mac.update(repositoryId.toByteArray(StandardCharsets.UTF_8))
        mac.update(0)
        mac.update(namespace.toByteArray(StandardCharsets.UTF_8))
        mac.update(0)
        mac.update(payloadBytes)
        val hex = mac.doFinal().joinToString("") { "%02x".format(it) }
        return PREFIX + hex
    }

    fun verify(
        secret: String,
        repositoryId: String,
        namespace: String,
        payloadBytes: ByteArray,
        providedSignature: String?
    ): Boolean {
        if (providedSignature.isNullOrBlank()) return false
        val expected = sign(secret, repositoryId, namespace, payloadBytes)
        return MessageDigest.isEqual(
            expected.toByteArray(StandardCharsets.UTF_8),
            providedSignature.toByteArray(StandardCharsets.UTF_8)
        )
    }
}

/**
 * HTTP client implementing the exact same [BlobStore], [ManifestStore], and [CheckpointLookup]
 * contracts as [io.github.cdsap.agentbuildreuse.core.storage.LocalFileStore].
 */
class HttpRemoteCheckpointStore(
    baseUrl: String,
    private val repositoryId: String,
    private val namespace: String = "default",
    private val bearerToken: String,
    private val signingSecret: String? = null,
    private val requireSignedManifests: Boolean = signingSecret != null,
    private val timeout: Duration = Duration.ofSeconds(20)
) : BatchBlobPresenceStore, ManifestStore, CheckpointLookup {

    private val normalizedBase: String = baseUrl.trimEnd('/')
    private val repoKey: String = Digests.sha256(Identifiers.requireValidRepositoryId(repositoryId))
        .removePrefix(Digests.SHA256_PREFIX)

    private val client: HttpClient = HttpClient.newBuilder()
        .connectTimeout(timeout)
        .followRedirects(HttpClient.Redirect.NORMAL)
        .build()

    init {
        Identifiers.requireValidNamespace(namespace)
    }

    override fun put(stream: InputStream): BlobRef {
        val baos = ByteArrayOutputStream()
        stream.copyTo(baos)
        return put(baos.toByteArray())
    }

    override fun put(bytes: ByteArray): BlobRef {
        val digest = Digests.sha256(bytes)
        val hex = Digests.sha256Hex(digest)
        val uri = URI.create("$normalizedBase/v1/repos/$repoKey/$namespace/blobs/sha256/$hex")
        val req = baseRequest(uri)
            .PUT(HttpRequest.BodyPublishers.ofByteArray(bytes))
            .header("Content-Type", "application/octet-stream")
            .header("X-ABR-Digest", digest)
            .build()
        val resp = send(req, HttpResponse.BodyHandlers.ofString())
        when (resp.statusCode()) {
            200, 201, 204 -> return BlobRef(digest, bytes.size.toLong())
            401, 403 -> throw UnauthorizedStoreAccessException("Unauthorized blob PUT (${resp.statusCode()}): ${resp.body()}")
            409 -> throw ArtifactConflictException("Conflicting blob at $digest: ${resp.body()}")
            else -> throw StorageException("Blob PUT failed (${resp.statusCode()}): ${resp.body()}")
        }
    }

    override fun get(digest: String): ByteArray? {
        val hex = Digests.sha256Hex(digest)
        val uri = URI.create("$normalizedBase/v1/repos/$repoKey/$namespace/blobs/sha256/$hex")
        val req = baseRequest(uri).GET().build()
        val resp = send(req, HttpResponse.BodyHandlers.ofByteArray())
        when (resp.statusCode()) {
            200 -> {
                val bytes = resp.body()
                val actual = Digests.sha256(bytes)
                if (actual != digest) {
                    throw CorruptedBlobException("Downloaded blob $digest failed integrity check (actual $actual)")
                }
                return bytes
            }
            404 -> return null
            401, 403 -> throw UnauthorizedStoreAccessException("Unauthorized blob GET (${resp.statusCode()})")
            422 -> throw CorruptedBlobException("Remote server reported corrupted blob $digest")
            else -> throw StorageException("Blob GET failed (${resp.statusCode()})")
        }
    }

    override fun exists(digest: String): Boolean {
        val hex = Digests.sha256Hex(digest)
        val uri = URI.create("$normalizedBase/v1/repos/$repoKey/$namespace/blobs/sha256/$hex")
        val req = baseRequest(uri).method("HEAD", HttpRequest.BodyPublishers.noBody()).build()
        val resp = send(req, HttpResponse.BodyHandlers.discarding())
        return when (resp.statusCode()) {
            200 -> true
            404 -> false
            401, 403 -> throw UnauthorizedStoreAccessException("Unauthorized blob HEAD (${resp.statusCode()})")
            else -> throw StorageException("Blob HEAD failed (${resp.statusCode()})")
        }
    }

    override fun verify(digest: String): Boolean = get(digest) != null

    override fun findMissing(digests: Collection<String>): Set<String> {
        val unique = digests.distinct().sorted()
        if (unique.isEmpty()) return emptySet()
        unique.forEach { Digests.requireValidSha256(it) }
        val payload = CanonicalJson.encodeCanonical(
            BatchMissingRequest.serializer(),
            BatchMissingRequest(digests = unique)
        ).toByteArray(StandardCharsets.UTF_8)
        val uri = URI.create("$normalizedBase/v1/repos/$repoKey/$namespace/cas/missing")
        val req = baseRequest(uri)
            .POST(HttpRequest.BodyPublishers.ofByteArray(payload))
            .header("Content-Type", "application/json")
            .build()
        val resp = send(req, HttpResponse.BodyHandlers.ofString())
        return when (resp.statusCode()) {
            200 -> CanonicalJson.decodeVersioned(
                BatchMissingResponse.serializer(),
                resp.body(),
                SchemaVersions.V1
            ).missingDigests.toSet()
            401, 403 -> throw UnauthorizedStoreAccessException("Unauthorized CAS missing check (${resp.statusCode()}): ${resp.body()}")
            else -> throw StorageException("CAS missing check failed (${resp.statusCode()}): ${resp.body()}")
        }
    }

    override fun publishCheckpoint(checkpoint: Checkpoint): String {
        Identifiers.requireValidRepositoryId(checkpoint.repositoryId)
        Identifiers.requireValidNamespace(checkpoint.namespace)
        Identifiers.requireValidId("checkpointId", checkpoint.checkpointId)
        val canonical = CanonicalJson.encodeCanonical(Checkpoint.serializer(), checkpoint)
        val bytes = canonical.toByteArray(StandardCharsets.UTF_8)
        val digest = Digests.sha256(bytes)

        val uri = URI.create(
            "$normalizedBase/v1/repos/${repoKeyOf(checkpoint.repositoryId)}/${checkpoint.namespace}/checkpoints/${checkpoint.checkpointId}"
        )
        val builder = baseRequest(uri)
            .PUT(HttpRequest.BodyPublishers.ofByteArray(bytes))
            .header("Content-Type", "application/json")
        if (signingSecret != null) {
            builder.header(
                ManifestSigner.HEADER_NAME,
                ManifestSigner.sign(signingSecret, checkpoint.repositoryId, checkpoint.namespace, bytes)
            )
        }
        val resp = send(builder.build(), HttpResponse.BodyHandlers.ofString())
        when (resp.statusCode()) {
            200, 201 -> return digest
            401, 403 -> throw UnauthorizedStoreAccessException("Unauthorized checkpoint publish (${resp.statusCode()}): ${resp.body()}")
            409 -> throw ArtifactConflictException("Conflicting checkpoint ${checkpoint.checkpointId}: ${resp.body()}")
            412 -> throw IncompleteCheckpointException("Checkpoint rejected due to missing referenced blobs: ${resp.body()}")
            else -> throw StorageException("Checkpoint publish failed (${resp.statusCode()}): ${resp.body()}")
        }
    }

    override fun readCheckpoint(repositoryId: String, namespace: String, checkpointId: String): Checkpoint? {
        Identifiers.requireValidRepositoryId(repositoryId)
        Identifiers.requireValidNamespace(namespace)
        Identifiers.requireValidId("checkpointId", checkpointId)

        val uri = URI.create("$normalizedBase/v1/repos/${repoKeyOf(repositoryId)}/$namespace/checkpoints/$checkpointId")
        val resp = send(baseRequest(uri).GET().build(), HttpResponse.BodyHandlers.ofByteArray())
        when (resp.statusCode()) {
            200 -> {
                val bytes = resp.body()
                if (requireSignedManifests) {
                    val sig = resp.headers().firstValue(ManifestSigner.HEADER_NAME).orElse(null)
                    val secret = signingSecret
                        ?: throw UntrustedManifestException("Signature required but no signingSecret configured")
                    if (!ManifestSigner.verify(secret, repositoryId, namespace, bytes, sig)) {
                        throw UntrustedManifestException("Invalid or missing manifest signature for checkpoint $checkpointId")
                    }
                }
                val cp = CanonicalJson.decodeVersioned(
                    Checkpoint.serializer(),
                    String(bytes, StandardCharsets.UTF_8),
                    SchemaVersions.V1
                )
                if (cp.repositoryId != repositoryId || cp.namespace != namespace || cp.checkpointId != checkpointId) {
                    throw UntrustedManifestException("Checkpoint repository/namespace/id mismatch")
                }
                return cp
            }
            404 -> return null
            401, 403 -> throw UnauthorizedStoreAccessException("Unauthorized checkpoint read (${resp.statusCode()})")
            else -> throw StorageException("Checkpoint read failed (${resp.statusCode()})")
        }
    }

    override fun checkpointDigest(repositoryId: String, namespace: String, checkpointId: String): String? {
        val cp = readCheckpoint(repositoryId, namespace, checkpointId) ?: return null
        return CanonicalJson.manifestDigest(Checkpoint.serializer(), cp)
    }

    override fun bindCommit(binding: CommitBinding, expectedPreviousRevision: Long?): CommitBinding {
        Identifiers.requireValidRepositoryId(binding.repositoryId)
        Identifiers.requireValidNamespace(binding.namespace)
        Identifiers.requireValidGitObjectId("commitSha", binding.commitSha)
        Identifiers.requireValidGitObjectId("treeSha", binding.treeSha)

        val canonical = CanonicalJson.encodeCanonical(CommitBinding.serializer(), binding)
        val bytes = canonical.toByteArray(StandardCharsets.UTF_8)
        val uri = URI.create(
            "$normalizedBase/v1/repos/${repoKeyOf(binding.repositoryId)}/${binding.namespace}/bindings/commits/${binding.commitSha}"
        )
        val builder = baseRequest(uri)
            .PUT(HttpRequest.BodyPublishers.ofByteArray(bytes))
            .header("Content-Type", "application/json")
        if (expectedPreviousRevision != null) {
            builder.header("If-Match", expectedPreviousRevision.toString())
        } else {
            builder.header("If-None-Match", "*")
        }
        val resp = send(builder.build(), HttpResponse.BodyHandlers.ofString())
        when (resp.statusCode()) {
            200, 201 -> return binding
            401, 403 -> throw UnauthorizedStoreAccessException("Unauthorized commit binding (${resp.statusCode()}): ${resp.body()}")
            409 -> throw ArtifactConflictException("Commit binding conflict: ${resp.body()}")
            412 -> throw IncompleteCheckpointException("Commit binding precondition failed: ${resp.body()}")
            else -> throw StorageException("Commit binding failed (${resp.statusCode()}): ${resp.body()}")
        }
    }

    override fun findByCommit(repositoryId: String, namespace: String, commitSha: String): CommitBinding? {
        Identifiers.requireValidRepositoryId(repositoryId)
        Identifiers.requireValidNamespace(namespace)
        Identifiers.requireValidGitObjectId("commitSha", commitSha)
        val uri = URI.create("$normalizedBase/v1/repos/${repoKeyOf(repositoryId)}/$namespace/bindings/commits/$commitSha")
        return fetchBinding(uri)
    }

    override fun findByTree(repositoryId: String, namespace: String, treeSha: String): CommitBinding? {
        Identifiers.requireValidRepositoryId(repositoryId)
        Identifiers.requireValidNamespace(namespace)
        Identifiers.requireValidGitObjectId("treeSha", treeSha)
        val uri = URI.create("$normalizedBase/v1/repos/${repoKeyOf(repositoryId)}/$namespace/bindings/trees/$treeSha")
        return fetchBinding(uri)
    }

    override fun resolveCheckpointByCommit(repositoryId: String, namespace: String, commitSha: String): Checkpoint? {
        val binding = findByCommit(repositoryId, namespace, commitSha) ?: return null
        val checkpoint = readCheckpoint(repositoryId, namespace, binding.checkpointId) ?: return null
        val actualDigest = CanonicalJson.manifestDigest(Checkpoint.serializer(), checkpoint)
        if (actualDigest != binding.checkpointDigest) {
            throw CorruptedBlobException("Checkpoint ${binding.checkpointId} digest mismatch against binding")
        }
        return checkpoint
    }

    private fun fetchBinding(uri: URI): CommitBinding? {
        val resp = send(baseRequest(uri).GET().build(), HttpResponse.BodyHandlers.ofString())
        return when (resp.statusCode()) {
            200 -> CanonicalJson.decodeVersioned(CommitBinding.serializer(), resp.body(), SchemaVersions.V1)
            404 -> null
            401, 403 -> throw UnauthorizedStoreAccessException("Unauthorized binding lookup (${resp.statusCode()})")
            else -> throw StorageException("Binding lookup failed (${resp.statusCode()})")
        }
    }

    private fun baseRequest(uri: URI): HttpRequest.Builder =
        HttpRequest.newBuilder(uri)
            .timeout(timeout)
            .header("Authorization", "Bearer $bearerToken")

    private fun <T> send(request: HttpRequest, handler: HttpResponse.BodyHandler<T>): HttpResponse<T> =
        try {
            client.send(request, handler)
        } catch (e: Exception) {
            throw StorageException("Remote checkpoint store unreachable: ${e.message}", e)
        }

    private fun repoKeyOf(repoId: String): String =
        Digests.sha256(Identifiers.requireValidRepositoryId(repoId)).removePrefix(Digests.SHA256_PREFIX)
}
