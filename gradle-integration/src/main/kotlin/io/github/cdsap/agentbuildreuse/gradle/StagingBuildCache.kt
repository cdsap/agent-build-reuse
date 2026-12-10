package io.github.cdsap.agentbuildreuse.gradle

import io.github.cdsap.agentbuildreuse.core.cache.StagingCacheStore
import io.github.cdsap.agentbuildreuse.core.digest.Digests
import io.github.cdsap.agentbuildreuse.core.journal.CacheServiceEvent
import io.github.cdsap.agentbuildreuse.core.journal.FileInvocationJournalStore
import io.github.cdsap.agentbuildreuse.core.model.CacheOrigin
import org.gradle.caching.BuildCacheEntryReader
import org.gradle.caching.BuildCacheEntryWriter
import org.gradle.caching.BuildCacheKey
import org.gradle.caching.BuildCacheService
import org.gradle.caching.BuildCacheServiceFactory
import org.gradle.caching.configuration.AbstractBuildCache
import org.slf4j.LoggerFactory
import java.io.ByteArrayInputStream
import java.net.URI
import java.net.http.HttpClient
import java.net.http.HttpRequest
import java.net.http.HttpResponse
import java.nio.file.Files
import java.nio.file.Path
import java.time.Duration
import java.time.Instant

/**
 * Gradle BuildCache configuration for local session staging with optional read-only upstream HTTP fallback.
 */
abstract class StagingBuildCache : AbstractBuildCache() {
    var stagingDir: String? = null
    var journalDir: String? = null
    var sessionId: String = "default"
    var upstreamUrl: String? = null
    var upstreamAuthHeader: String? = null
    var retainUpstreamLocally: Boolean = false
    var maxEntrySizeBytes: Long = 256L * 1024L * 1024L
    var maxTotalBytes: Long = 2L * 1024L * 1024L * 1024L
    var httpTimeoutSeconds: Long = 15L
    var maxRetries: Int = 2
}

class StagingBuildCacheServiceFactory : BuildCacheServiceFactory<StagingBuildCache> {
    override fun createBuildCacheService(
        configuration: StagingBuildCache,
        describer: BuildCacheServiceFactory.Describer
    ): BuildCacheService {
        val dir = requireNotNull(configuration.stagingDir) {
            "StagingBuildCache.stagingDir must be configured"
        }
        val safeUpstream = configuration.upstreamUrl?.replace(Regex("(https?://)([^/@\\s:]+):([^/@\\s]+)@"), "$1<REDACTED>@")
        describer
            .type("AgentBuildReuseStagingCache")
            .config("stagingDir", dir)
            .config("sessionId", configuration.sessionId)
            .config("upstreamConfigured", (safeUpstream != null).toString())

        val stagingStore = StagingCacheStore(
            rootDir = Path.of(dir),
            maxEntrySizeBytes = configuration.maxEntrySizeBytes,
            maxTotalBytes = configuration.maxTotalBytes
        )
        val journalStore = configuration.journalDir?.let { FileInvocationJournalStore(Path.of(it)) }
        return StagingBuildCacheService(
            stagingStore = stagingStore,
            journalStore = journalStore,
            sessionId = configuration.sessionId,
            upstreamUrl = configuration.upstreamUrl,
            upstreamAuthHeader = configuration.upstreamAuthHeader,
            retainUpstreamLocally = configuration.retainUpstreamLocally,
            httpTimeout = Duration.ofSeconds(configuration.httpTimeoutSeconds),
            maxRetries = configuration.maxRetries
        )
    }
}

class StagingBuildCacheService(
    private val stagingStore: StagingCacheStore,
    private val journalStore: FileInvocationJournalStore?,
    private val sessionId: String,
    private val upstreamUrl: String?,
    private val upstreamAuthHeader: String?,
    private val retainUpstreamLocally: Boolean,
    private val httpTimeout: Duration = Duration.ofSeconds(15),
    private val maxRetries: Int = 2
) : BuildCacheService {

    private val logger = LoggerFactory.getLogger(StagingBuildCacheService::class.java)

    private val httpClient: HttpClient by lazy {
        HttpClient.newBuilder()
            .connectTimeout(httpTimeout)
            .followRedirects(HttpClient.Redirect.NORMAL)
            .build()
    }

    private fun currentInvocationId(): String {
        return journalStore?.readActiveInvocation(sessionId)?.invocationId ?: "direct-gradle"
    }

    override fun load(key: BuildCacheKey, reader: BuildCacheEntryReader): Boolean {
        val hash = key.hashCode
        try {
            stagingStore.validateCacheKey(hash)
        } catch (_: Exception) {
            return false
        }

        // 1. Check session staging first (verified by SHA-256 before handing to Gradle)
        val staged = try {
            stagingStore.readVerified(hash)
        } catch (_: Exception) {
            // Corrupted staging entry must never be delivered to Gradle; treat as miss
            null
        }
        if (staged != null) {
            val (meta, bytes) = staged
            reader.readFrom(ByteArrayInputStream(bytes))
            recordEvent(
                nativeKey = hash,
                operation = "LOAD",
                origin = if (meta.origin == CacheOrigin.UPSTREAM_REMOTE) CacheOrigin.UPSTREAM_REMOTE else CacheOrigin.STAGING_LOCAL,
                hit = true,
                sizeBytes = meta.sizeBytes,
                payloadDigest = meta.payloadDigest
            )
            return true
        }

        // 2. Fallback to read-only upstream HTTP GET (never write-through to upstream)
        if (!upstreamUrl.isNullOrBlank()) {
            val downloaded = fetchFromUpstreamSafely(hash)
            if (downloaded != null) {
                val digest = Digests.sha256(downloaded)
                if (retainUpstreamLocally) {
                    try {
                        stagingStore.stageFromWriter(
                            nativeKey = hash,
                            origin = CacheOrigin.UPSTREAM_REMOTE,
                            invocationId = currentInvocationId()
                        ) { out -> out.write(downloaded) }
                    } catch (_: Exception) {
                        // Optional local retention failure does not block load
                    }
                }
                reader.readFrom(ByteArrayInputStream(downloaded))
                recordEvent(
                    nativeKey = hash,
                    operation = "LOAD",
                    origin = CacheOrigin.UPSTREAM_REMOTE,
                    hit = true,
                    sizeBytes = downloaded.size.toLong(),
                    payloadDigest = digest
                )
                return true
            }
        }

        recordEvent(
            nativeKey = hash,
            operation = "LOAD",
            origin = CacheOrigin.UNKNOWN,
            hit = false,
            sizeBytes = 0,
            payloadDigest = null
        )
        return false
    }

    override fun store(key: BuildCacheKey, writer: BuildCacheEntryWriter) {
        val hash = key.hashCode
        try {
            stagingStore.validateCacheKey(hash)
        } catch (_: Exception) {
            return
        }
        // Stage locally ONLY — never issue upstream PUTs during agent iterations.
        val meta = stagingStore.stageFromWriter(
            nativeKey = hash,
            origin = CacheOrigin.LOCAL_AGENT,
            invocationId = currentInvocationId()
        ) { out ->
            writer.writeTo(out)
        } ?: return

        recordEvent(
            nativeKey = hash,
            operation = "STORE",
            origin = CacheOrigin.LOCAL_AGENT,
            hit = false,
            sizeBytes = meta.sizeBytes,
            payloadDigest = meta.payloadDigest
        )
    }

    override fun close() {
        // Nothing persistent to close; staging files are atomically flushed per store.
    }

    private fun fetchFromUpstreamSafely(key: String): ByteArray? {
        val base = upstreamUrl!!.trimEnd('/')
        val uri = URI.create("$base/$key")
        val reqBuilder = HttpRequest.newBuilder(uri)
            .GET()
            .timeout(httpTimeout)
        if (!upstreamAuthHeader.isNullOrBlank()) {
            reqBuilder.header("Authorization", upstreamAuthHeader)
        }
        val request = reqBuilder.build()

        for (attempt in 0..maxRetries) {
            val tmpFile = Files.createTempFile(stagingStore.rootDir.resolve(".tmp"), "upstream-$key-", ".part")
            try {
                val response = httpClient.send(request, HttpResponse.BodyHandlers.ofFile(tmpFile))
                when (response.statusCode()) {
                    200 -> {
                        val expectedLen = response.headers().firstValueAsLong("Content-Length").orElse(-1L)
                        val actualLen = Files.size(tmpFile)
                        if (expectedLen >= 0L && actualLen != expectedLen) {
                            // Truncated/interrupted download — reject and retry
                            continue
                        }
                        if (actualLen > stagingStore.maxEntrySizeBytes) {
                            return null
                        }
                        return Files.readAllBytes(tmpFile)
                    }
                    404 -> return null
                    in 500..599 -> {
                        if (attempt == maxRetries) return null
                    }
                    else -> return null
                }
            } catch (e: Exception) {
                logger.warn("Upstream build cache GET failed for key {} (attempt {}): {}", key, attempt + 1, e.message)
                if (attempt == maxRetries) return null
            } finally {
                Files.deleteIfExists(tmpFile)
            }
        }
        return null
    }

    private fun recordEvent(
        nativeKey: String,
        operation: String,
        origin: CacheOrigin,
        hit: Boolean,
        sizeBytes: Long,
        payloadDigest: String?
    ) {
        val store = journalStore ?: return
        try {
            store.appendCacheEvent(
                CacheServiceEvent(
                    invocationId = currentInvocationId(),
                    sessionId = sessionId,
                    nativeKey = nativeKey,
                    operation = operation,
                    origin = origin,
                    hit = hit,
                    sizeBytes = sizeBytes,
                    payloadDigest = payloadDigest,
                    timestamp = Instant.now().toString()
                )
            )
        } catch (_: Exception) {
            // Diagnostics must not fail the Gradle build
        }
    }
}
