package io.github.cdsap.agentbuildreuse.core.remote

import com.sun.net.httpserver.HttpExchange
import com.sun.net.httpserver.HttpServer
import io.github.cdsap.agentbuildreuse.core.digest.Digests
import io.github.cdsap.agentbuildreuse.core.json.CanonicalJson
import io.github.cdsap.agentbuildreuse.core.model.Checkpoint
import io.github.cdsap.agentbuildreuse.core.model.CommitBinding
import io.github.cdsap.agentbuildreuse.core.model.SchemaVersions
import io.github.cdsap.agentbuildreuse.core.storage.BatchMissingRequest
import io.github.cdsap.agentbuildreuse.core.storage.BatchMissingResponse
import io.github.cdsap.agentbuildreuse.core.storage.LocalFileStore
import io.github.cdsap.agentbuildreuse.core.validation.ArtifactConflictException
import io.github.cdsap.agentbuildreuse.core.validation.CorruptedBlobException
import java.net.InetSocketAddress
import java.nio.charset.StandardCharsets
import java.nio.file.Path
import java.time.Instant
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.CopyOnWriteArrayList

enum class TokenRole {
    PRODUCER_WRITE,
    PROMOTER_BIND,
    CI_READ
}

data class ScopedToken(
    val token: String,
    val subject: String,
    val repositoryId: String,
    val namespace: String,
    val roles: Set<TokenRole>
)

data class AuditRecord(
    val timestamp: String,
    val subject: String,
    val method: String,
    val path: String,
    val statusCode: Int
)

/**
 * Reference repository-scoped HTTP checkpoint storage backend enforcing:
 * - Separate producer-write, promoter-bind, and CI read-only scopes per repo/namespace
 * - Content-addressed blob digest verification on upload
 * - Complete-before-publish check (all referenced stateArtifact blobs must exist before publishing manifest)
 * - Optional HMAC-SHA256 manifest provenance signing/verification
 * - Audit logging
 */
class ScopedHttpCheckpointServer(
    storageDir: Path,
    tokens: List<ScopedToken>,
    private val signingSecret: String? = null,
    host: String = "127.0.0.1",
    port: Int = 0
) : AutoCloseable {

    val localStore: LocalFileStore = LocalFileStore(storageDir)
    private val tokensBySecret: Map<String, ScopedToken> = tokens.associateBy { it.token }
    private val signatures = ConcurrentHashMap<String, String>()
    val auditLog: CopyOnWriteArrayList<AuditRecord> = CopyOnWriteArrayList()

    private val server: HttpServer = HttpServer.create(InetSocketAddress(host, port), 0).apply {
        createContext("/v1/repos/") { exchange -> handle(exchange) }
        start()
    }

    val baseUrl: String get() = "http://127.0.0.1:${server.address.port}"

    private fun handle(exchange: HttpExchange) {
        val auth = exchange.requestHeaders.getFirst("Authorization")?.removePrefix("Bearer ")?.trim()
        val token = auth?.let { tokensBySecret[it] }
        if (token == null) {
            respond(exchange, "anonymous", 401, "Missing or invalid bearer token")
            return
        }

        val path = exchange.requestURI.path
        val segments = path.removePrefix("/v1/repos/").split('/')
        if (segments.size < 4) {
            respond(exchange, token.subject, 404, "Not found")
            return
        }

        val requestedRepoKey = segments[0]
        val requestedNamespace = segments[1]
        val expectedRepoKey = Digests.sha256(token.repositoryId).removePrefix(Digests.SHA256_PREFIX)
        if (requestedRepoKey != expectedRepoKey || requestedNamespace != token.namespace) {
            respond(exchange, token.subject, 403, "Token scope mismatch for repository/namespace")
            return
        }

        try {
            when (segments[2]) {
                "blobs" -> handleBlob(exchange, token, segments)
                "cas" -> handleCas(exchange, token, segments)
                "checkpoints" -> handleCheckpoint(exchange, token, segments)
                "bindings" -> handleBinding(exchange, token, segments)
                else -> respond(exchange, token.subject, 404, "Unknown resource")
            }
        } catch (e: ArtifactConflictException) {
            respond(exchange, token.subject, 409, e.message ?: "Conflict")
        } catch (e: CorruptedBlobException) {
            respond(exchange, token.subject, 422, e.message ?: "Corrupted blob")
        } catch (e: Exception) {
            respond(exchange, token.subject, 400, e.message ?: "Bad request")
        }
    }

    private fun handleBlob(exchange: HttpExchange, token: ScopedToken, segments: List<String>) {
        if (segments.size != 5 || segments[3] != "sha256") {
            respond(exchange, token.subject, 404, "Invalid blob path")
            return
        }
        val digest = "${Digests.SHA256_PREFIX}${segments[4]}"
        when (exchange.requestMethod) {
            "PUT" -> {
                if (TokenRole.PRODUCER_WRITE !in token.roles && TokenRole.PROMOTER_BIND !in token.roles) {
                    respond(exchange, token.subject, 403, "Write role required")
                    return
                }
                val bytes = exchange.requestBody.readAllBytes()
                val actual = Digests.sha256(bytes)
                if (actual != digest) {
                    respond(exchange, token.subject, 400, "Digest mismatch: expected $digest got $actual")
                    return
                }
                localStore.put(bytes)
                respond(exchange, token.subject, 201, digest)
            }
            "GET" -> {
                val bytes = localStore.get(digest)
                if (bytes == null) {
                    respond(exchange, token.subject, 404, "Not found")
                } else {
                    respondBytes(exchange, token.subject, 200, bytes)
                }
            }
            "HEAD" -> {
                val status = if (localStore.exists(digest)) 200 else 404
                auditLog += AuditRecord(Instant.now().toString(), token.subject, "HEAD", exchange.requestURI.path, status)
                exchange.sendResponseHeaders(status, -1)
                exchange.close()
            }
            else -> respond(exchange, token.subject, 405, "Method not allowed")
        }
    }

    private fun handleCas(exchange: HttpExchange, token: ScopedToken, segments: List<String>) {
        // POST /v1/repos/{repoKey}/{ns}/cas/missing
        if (segments.size == 4 && segments[3] == "missing") {
            if (exchange.requestMethod != "POST") {
                respond(exchange, token.subject, 405, "Method not allowed")
                return
            }
            val body = String(exchange.requestBody.readAllBytes(), StandardCharsets.UTF_8)
            val req = CanonicalJson.decodeVersioned(BatchMissingRequest.serializer(), body, SchemaVersions.V1)
            val missing = req.digests.distinct().filter { digest ->
                Digests.requireValidSha256(digest)
                !localStore.exists(digest)
            }.sorted()
            val respBytes = CanonicalJson.encodeCanonical(
                BatchMissingResponse.serializer(),
                BatchMissingResponse(missingDigests = missing)
            ).toByteArray(StandardCharsets.UTF_8)
            respondBytes(exchange, token.subject, 200, respBytes, "application/json")
            return
        }
        // PUT/GET/HEAD /v1/repos/{repoKey}/{ns}/cas/blobs/sha256/{hex}
        if (segments.size == 6 && segments[3] == "blobs" && segments[4] == "sha256") {
            handleBlob(exchange, token, listOf(segments[0], segments[1], "blobs", "sha256", segments[5]))
            return
        }
        respond(exchange, token.subject, 404, "Invalid CAS path")
    }

    private fun handleCheckpoint(exchange: HttpExchange, token: ScopedToken, segments: List<String>) {
        if (segments.size != 4) {
            respond(exchange, token.subject, 404, "Invalid checkpoint path")
            return
        }
        val checkpointId = segments[3]
        val sigKey = "${token.repositoryId}|${token.namespace}|$checkpointId"

        when (exchange.requestMethod) {
            "PUT" -> {
                if (TokenRole.PROMOTER_BIND !in token.roles && TokenRole.PRODUCER_WRITE !in token.roles) {
                    respond(exchange, token.subject, 403, "Publish role required")
                    return
                }
                val bytes = exchange.requestBody.readAllBytes()
                val cp = CanonicalJson.decodeVersioned(
                    Checkpoint.serializer(),
                    String(bytes, StandardCharsets.UTF_8),
                    SchemaVersions.V1
                )
                if (cp.repositoryId != token.repositoryId || cp.namespace != token.namespace || cp.checkpointId != checkpointId) {
                    respond(exchange, token.subject, 403, "Checkpoint identity does not match scoped path")
                    return
                }
                // Verify ALL referenced state artifact blobs exist before publishing manifest
                val missingBlobs = cp.stateArtifacts.map { it.blobDigest }.filter { !localStore.exists(it) }
                if (missingBlobs.isNotEmpty()) {
                    respond(exchange, token.subject, 412, "Missing referenced blobs: ${missingBlobs.joinToString(",")}")
                    return
                }
                if (signingSecret != null) {
                    val providedSig = exchange.requestHeaders.getFirst(ManifestSigner.HEADER_NAME)
                    val canonicalBytes = CanonicalJson.encodeCanonical(Checkpoint.serializer(), cp)
                        .toByteArray(StandardCharsets.UTF_8)
                    val verifiedSig = if (providedSig != null) {
                        if (!ManifestSigner.verify(signingSecret, cp.repositoryId, cp.namespace, canonicalBytes, providedSig)) {
                            respond(exchange, token.subject, 403, "Invalid manifest signature")
                            return
                        }
                        providedSig
                    } else {
                        ManifestSigner.sign(signingSecret, cp.repositoryId, cp.namespace, canonicalBytes)
                    }
                    signatures[sigKey] = verifiedSig
                }
                val digest = localStore.publishCheckpoint(cp)
                respond(exchange, token.subject, 201, digest)
            }
            "GET" -> {
                val cp = localStore.readCheckpoint(token.repositoryId, token.namespace, checkpointId)
                if (cp == null) {
                    respond(exchange, token.subject, 404, "Not found")
                    return
                }
                val canonicalBytes = CanonicalJson.encodeCanonical(Checkpoint.serializer(), cp)
                    .toByteArray(StandardCharsets.UTF_8)
                signatures[sigKey]?.let { sig ->
                    exchange.responseHeaders.add(ManifestSigner.HEADER_NAME, sig)
                }
                respondBytes(exchange, token.subject, 200, canonicalBytes, "application/json")
            }
            else -> respond(exchange, token.subject, 405, "Method not allowed")
        }
    }

    private fun handleBinding(exchange: HttpExchange, token: ScopedToken, segments: List<String>) {
        if (segments.size != 5) {
            respond(exchange, token.subject, 404, "Invalid binding path")
            return
        }
        val kind = segments[3]
        val sha = segments[4]
        when (exchange.requestMethod) {
            "PUT" -> {
                if (kind != "commits") {
                    respond(exchange, token.subject, 405, "Only commit bindings are writable")
                    return
                }
                if (TokenRole.PROMOTER_BIND !in token.roles) {
                    respond(exchange, token.subject, 403, "Promoter role required to bind commits")
                    return
                }
                val body = String(exchange.requestBody.readAllBytes(), StandardCharsets.UTF_8)
                val binding = CanonicalJson.decodeVersioned(CommitBinding.serializer(), body, SchemaVersions.V1)
                if (binding.repositoryId != token.repositoryId || binding.namespace != token.namespace || binding.commitSha != sha) {
                    respond(exchange, token.subject, 403, "Binding identity mismatch")
                    return
                }
                val cpDigest = localStore.checkpointDigest(token.repositoryId, token.namespace, binding.checkpointId)
                if (cpDigest == null || cpDigest != binding.checkpointDigest) {
                    respond(exchange, token.subject, 412, "Referenced checkpoint missing or digest mismatch")
                    return
                }
                val expectedPrev = exchange.requestHeaders.getFirst("If-Match")?.toLongOrNull()
                localStore.bindCommit(binding, expectedPreviousRevision = expectedPrev)
                respond(exchange, token.subject, 201, binding.checkpointId)
            }
            "GET" -> {
                val found = when (kind) {
                    "commits" -> localStore.findByCommit(token.repositoryId, token.namespace, sha)
                    "trees" -> localStore.findByTree(token.repositoryId, token.namespace, sha)
                    else -> null
                }
                if (found == null) {
                    respond(exchange, token.subject, 404, "Not found")
                } else {
                    val bytes = CanonicalJson.encodeCanonical(CommitBinding.serializer(), found)
                        .toByteArray(StandardCharsets.UTF_8)
                    respondBytes(exchange, token.subject, 200, bytes, "application/json")
                }
            }
            else -> respond(exchange, token.subject, 405, "Method not allowed")
        }
    }

    private fun respond(exchange: HttpExchange, subject: String, status: Int, text: String) {
        respondBytes(exchange, subject, status, text.toByteArray(StandardCharsets.UTF_8), "text/plain")
    }

    private fun respondBytes(
        exchange: HttpExchange,
        subject: String,
        status: Int,
        bytes: ByteArray,
        contentType: String = "application/octet-stream"
    ) {
        auditLog += AuditRecord(Instant.now().toString(), subject, exchange.requestMethod, exchange.requestURI.path, status)
        exchange.responseHeaders.add("Content-Type", contentType)
        exchange.sendResponseHeaders(status, bytes.size.toLong())
        exchange.responseBody.use { it.write(bytes) }
        exchange.close()
    }

    override fun close() {
        server.stop(0)
    }
}
