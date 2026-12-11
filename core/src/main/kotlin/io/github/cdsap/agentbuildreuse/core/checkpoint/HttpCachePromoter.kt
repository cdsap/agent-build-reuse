package io.github.cdsap.agentbuildreuse.core.checkpoint

import io.github.cdsap.agentbuildreuse.core.cache.StagedEntryMetadata
import io.github.cdsap.agentbuildreuse.core.cache.StagingCacheStore
import io.github.cdsap.agentbuildreuse.core.digest.Digests
import io.github.cdsap.agentbuildreuse.core.journal.CacheServiceEvent
import io.github.cdsap.agentbuildreuse.core.model.CacheEntry
import io.github.cdsap.agentbuildreuse.core.model.CacheOrigin
import io.github.cdsap.agentbuildreuse.core.model.Checkpoint
import io.github.cdsap.agentbuildreuse.core.model.SourceState
import io.github.cdsap.agentbuildreuse.core.model.TrustPolicy
import io.github.cdsap.agentbuildreuse.core.storage.ManifestStore
import io.github.cdsap.agentbuildreuse.core.validation.ArtifactConflictException
import java.net.URI
import java.net.http.HttpClient
import java.net.http.HttpRequest
import java.net.http.HttpResponse
import java.time.Duration
import java.time.Instant

enum class PromotionMode {
    FINAL_VALIDATION,
    SESSION_ALL_EXPERIMENTAL,
    KEY_ATTRIBUTED_OPT_IN
}

data class PromotionPlan(
    val mode: PromotionMode,
    val totalStagedEntries: Int,
    val totalStagedBytes: Long,
    val selectedEntries: List<StagedEntryMetadata>,
    val excludedObsoleteKeys: List<String>,
    val excludedUpstreamKeys: List<String>
) {
    val selectedBytes: Long get() = selectedEntries.sumOf { it.sizeBytes }
}

data class PromotionReport(
    val success: Boolean,
    val dryRun: Boolean,
    val mode: PromotionMode,
    val validationMs: Long,
    val uploadMs: Long,
    val totalStagedEntries: Int,
    val totalStagedBytes: Long,
    val selectedEntriesCount: Int,
    val selectedBytes: Long,
    val uploadedCount: Int,
    val skippedAlreadyPresentCount: Int,
    val failedKeys: Map<String, String> = emptyMap(),
    val checkpoint: Checkpoint? = null,
    val checkpointDigest: String? = null
)

/**
 * Selects relevant native Gradle cache entries and promotes opaque payloads to a repository-scoped HTTP cache.
 */
class HttpCachePromoter(
    private val stagingStore: StagingCacheStore,
    private val manifestStore: ManifestStore,
    private val httpTimeout: Duration = Duration.ofSeconds(30),
    private val maxRetries: Int = 2,
    private val checkConflictsBeforePut: Boolean = true
) {
    private val httpClient: HttpClient = HttpClient.newBuilder()
        .connectTimeout(httpTimeout)
        .followRedirects(HttpClient.Redirect.NORMAL)
        .build()

    /**
     * Plans promotion directly from a verified set of attributed local native keys (ABR-11 / ABR-17),
     * excluding obsolete and upstream-originated keys without requiring a fresh validation build.
     */
    fun planPromotionForAttributedKeys(attributedKeys: Set<String>): PromotionPlan {
        val allStaged = stagingStore.listEntries()
        val stagedByKey = allStaged.associateBy { it.nativeKey }
        val totalStagedBytes = allStaged.sumOf { it.sizeBytes }

        val selected = mutableListOf<StagedEntryMetadata>()
        val excludedUpstream = mutableListOf<String>()

        for (key in attributedKeys.sorted()) {
            val meta = stagedByKey[key] ?: continue
            if (meta.origin == CacheOrigin.UPSTREAM_REMOTE) {
                excludedUpstream += key
            } else {
                selected += meta
            }
        }
        val selectedKeySet = selected.map { it.nativeKey }.toSet()
        val excludedObsolete = allStaged
            .filter { it.nativeKey !in selectedKeySet && it.origin != CacheOrigin.UPSTREAM_REMOTE }
            .map { it.nativeKey }
            .sorted()

        return PromotionPlan(
            mode = PromotionMode.KEY_ATTRIBUTED_OPT_IN,
            totalStagedEntries = allStaged.size,
            totalStagedBytes = totalStagedBytes,
            selectedEntries = selected,
            excludedObsoleteKeys = excludedObsolete,
            excludedUpstreamKeys = excludedUpstream.distinct().sorted()
        )
    }

    /**
     * Computes which staged entries should be promoted based on observed events during final validation
     * (default) or experimental session-all mode.
     */
    fun planPromotion(
        mode: PromotionMode,
        validationCacheEvents: List<CacheServiceEvent>
    ): PromotionPlan {
        val allStaged = stagingStore.listEntries()
        val stagedByKey = allStaged.associateBy { it.nativeKey }
        val totalStagedBytes = allStaged.sumOf { it.sizeBytes }

        if (mode == PromotionMode.SESSION_ALL_EXPERIMENTAL) {
            val localEntries = allStaged.filter { it.origin == CacheOrigin.LOCAL_AGENT || it.origin == CacheOrigin.STAGING_LOCAL }
            val upstreamKeys = allStaged.filter { it.origin == CacheOrigin.UPSTREAM_REMOTE }.map { it.nativeKey }
            return PromotionPlan(
                mode = mode,
                totalStagedEntries = allStaged.size,
                totalStagedBytes = totalStagedBytes,
                selectedEntries = localEntries,
                excludedObsoleteKeys = emptyList(),
                excludedUpstreamKeys = upstreamKeys
            )
        }

        // FINAL_VALIDATION mode: select ONLY local-agent entries observed as hits or newly stored during validation.
        val observedUpstreamOnly = mutableSetOf<String>()
        val selectedKeys = linkedSetOf<String>()
        for (event in validationCacheEvents) {
            when {
                event.operation == "LOAD" && event.hit && event.origin == CacheOrigin.UPSTREAM_REMOTE -> {
                    observedUpstreamOnly += event.nativeKey
                }
                (event.operation == "LOAD" && event.hit && (event.origin == CacheOrigin.STAGING_LOCAL || event.origin == CacheOrigin.LOCAL_AGENT)) ||
                    (event.operation == "STORE" && event.origin == CacheOrigin.LOCAL_AGENT) -> {
                    if (event.nativeKey in stagedByKey) {
                        selectedKeys += event.nativeKey
                    }
                }
            }
        }
        // Never promote entries that were served solely from upstream
        selectedKeys.removeAll(observedUpstreamOnly)

        val selected = selectedKeys.mapNotNull { stagedByKey[it] }
        val excludedObsolete = allStaged
            .map { it.nativeKey }
            .filter { it !in selectedKeys && it !in observedUpstreamOnly }

        return PromotionPlan(
            mode = mode,
            totalStagedEntries = allStaged.size,
            totalStagedBytes = totalStagedBytes,
            selectedEntries = selected,
            excludedObsoleteKeys = excludedObsolete,
            excludedUpstreamKeys = observedUpstreamOnly.sorted()
        )
    }

    /**
     * Uploads selected opaque entries to [targetScopedCacheUrl] and publishes an immutable [Checkpoint]
     * ONLY if every single selected entry succeeds.
     */
    fun promote(
        plan: PromotionPlan,
        targetScopedCacheUrl: String,
        repositoryId: String,
        namespace: String,
        sourceState: SourceState,
        selectedInvocationIds: List<String>,
        requiredTasks: List<String>,
        producerIdentity: String,
        validationMs: Long = 0L,
        dryRun: Boolean = false,
        authHeader: String? = null
    ): PromotionReport {
        val checkpointId = computeCheckpointId(repositoryId, namespace, sourceState, requiredTasks, plan.selectedEntries)

        if (dryRun) {
            return PromotionReport(
                success = true,
                dryRun = true,
                mode = plan.mode,
                validationMs = validationMs,
                uploadMs = 0L,
                totalStagedEntries = plan.totalStagedEntries,
                totalStagedBytes = plan.totalStagedBytes,
                selectedEntriesCount = plan.selectedEntries.size,
                selectedBytes = plan.selectedBytes,
                uploadedCount = 0,
                skippedAlreadyPresentCount = 0,
                checkpoint = null,
                checkpointDigest = null
            )
        }

        // Pin selected keys in staging for the duration of promotion
        stagingStore.pinCheckpointKeys(checkpointId, plan.selectedEntries.map { it.nativeKey })

        val uploadStart = System.nanoTime()
        var uploaded = 0
        var skipped = 0
        val failures = linkedMapOf<String, String>()
        val promotedCacheEntries = mutableListOf<CacheEntry>()
        val baseUrl = targetScopedCacheUrl.trimEnd('/')

        for (meta in plan.selectedEntries) {
            val verified = try {
                stagingStore.readVerified(meta.nativeKey)
            } catch (e: Exception) {
                failures[meta.nativeKey] = "CORRUPT_STAGED_ENTRY: ${e.message}"
                continue
            }
            if (verified == null) {
                failures[meta.nativeKey] = "MISSING_STAGED_ENTRY"
                continue
            }
            val (_, bytes) = verified

            val outcome = uploadSingleEntry(baseUrl, meta.nativeKey, meta.payloadDigest, bytes, authHeader)
            when (outcome) {
                UploadOutcome.UPLOADED -> {
                    uploaded++
                    promotedCacheEntries += stagingStore.toCacheEntry(meta)
                }
                UploadOutcome.ALREADY_PRESENT_IDENTICAL -> {
                    skipped++
                    promotedCacheEntries += stagingStore.toCacheEntry(meta)
                }
                is UploadOutcome.FAILED -> {
                    failures[meta.nativeKey] = outcome.reason
                }
            }
        }
        val uploadMs = (System.nanoTime() - uploadStart) / 1_000_000L

        // Partial uploads MUST NOT publish a complete checkpoint!
        if (failures.isNotEmpty()) {
            return PromotionReport(
                success = false,
                dryRun = false,
                mode = plan.mode,
                validationMs = validationMs,
                uploadMs = uploadMs,
                totalStagedEntries = plan.totalStagedEntries,
                totalStagedBytes = plan.totalStagedBytes,
                selectedEntriesCount = plan.selectedEntries.size,
                selectedBytes = plan.selectedBytes,
                uploadedCount = uploaded,
                skippedAlreadyPresentCount = skipped,
                failedKeys = failures,
                checkpoint = null,
                checkpointDigest = null
            )
        }

        val checkpoint = Checkpoint(
            checkpointId = checkpointId,
            repositoryId = repositoryId,
            namespace = namespace,
            sourceState = sourceState,
            selectedInvocationIds = selectedInvocationIds.distinct().sorted(),
            requestedTaskCoverage = requiredTasks.distinct().sorted(),
            cacheEntries = promotedCacheEntries.sortedBy { it.nativeKey },
            stateArtifacts = emptyList(),
            trustPolicy = TrustPolicy(
                producerType = "trusted-agent",
                producerIdentity = producerIdentity
            ),
            createdAt = Instant.now().toString()
        )
        val digest = try {
            manifestStore.publishCheckpoint(checkpoint)
        } catch (e: ArtifactConflictException) {
            // Re-read if already published with same checkpointId
            manifestStore.checkpointDigest(repositoryId, namespace, checkpointId)
                ?: throw e
        }

        return PromotionReport(
            success = true,
            dryRun = false,
            mode = plan.mode,
            validationMs = validationMs,
            uploadMs = uploadMs,
            totalStagedEntries = plan.totalStagedEntries,
            totalStagedBytes = plan.totalStagedBytes,
            selectedEntriesCount = plan.selectedEntries.size,
            selectedBytes = plan.selectedBytes,
            uploadedCount = uploaded,
            skippedAlreadyPresentCount = skipped,
            checkpoint = checkpoint,
            checkpointDigest = digest
        )
    }

    private sealed class UploadOutcome {
        data object UPLOADED : UploadOutcome()
        data object ALREADY_PRESENT_IDENTICAL : UploadOutcome()
        data class FAILED(val reason: String) : UploadOutcome()
    }

    private fun uploadSingleEntry(
        baseUrl: String,
        nativeKey: String,
        expectedDigest: String,
        bytes: ByteArray,
        authHeader: String?
    ): UploadOutcome {
        val uri = URI.create("$baseUrl/$nativeKey")

        if (checkConflictsBeforePut) {
            val existing = probeExisting(uri, authHeader)
            if (existing != null) {
                val remoteDigest = Digests.sha256(existing)
                return if (remoteDigest == expectedDigest) {
                    UploadOutcome.ALREADY_PRESENT_IDENTICAL
                } else {
                    UploadOutcome.FAILED("CONFLICTING_REMOTE_PAYLOAD: remote=$remoteDigest local=$expectedDigest")
                }
            }
        }

        val reqBuilder = HttpRequest.newBuilder(uri)
            .PUT(HttpRequest.BodyPublishers.ofByteArray(bytes))
            .header("Content-Type", "application/vnd.gradle.build-cache-artifact.v2")
            .timeout(httpTimeout)
        if (!authHeader.isNullOrBlank()) {
            reqBuilder.header("Authorization", authHeader)
        }
        val request = reqBuilder.build()

        var lastError = "UNKNOWN"
        for (attempt in 0..maxRetries) {
            try {
                val resp = httpClient.send(request, HttpResponse.BodyHandlers.discarding())
                if (resp.statusCode() in 200..299) {
                    return UploadOutcome.UPLOADED
                }
                lastError = "HTTP_${resp.statusCode()}"
                if (resp.statusCode() in 400..499) {
                    break
                }
            } catch (e: Exception) {
                lastError = e.message ?: e.javaClass.simpleName
            }
        }
        return UploadOutcome.FAILED(lastError)
    }

    private fun probeExisting(uri: URI, authHeader: String?): ByteArray? {
        val reqBuilder = HttpRequest.newBuilder(uri).GET().timeout(httpTimeout)
        if (!authHeader.isNullOrBlank()) {
            reqBuilder.header("Authorization", authHeader)
        }
        return try {
            val resp = httpClient.send(reqBuilder.build(), HttpResponse.BodyHandlers.ofByteArray())
            if (resp.statusCode() == 200) resp.body() else null
        } catch (_: Exception) {
            null
        }
    }

    private fun computeCheckpointId(
        repositoryId: String,
        namespace: String,
        sourceState: SourceState,
        requiredTasks: List<String>,
        entries: List<StagedEntryMetadata>
    ): String {
        val parts = listOf(
            repositoryId,
            namespace,
            sourceState.gitTreeSha ?: "no-tree",
            sourceState.externalInputsDigest,
            requiredTasks.sorted().joinToString(","),
            entries.map { "${it.nativeKey}:${it.payloadDigest}" }.sorted().joinToString(",")
        )
        val hex = Digests.sha256Parts(parts).removePrefix(Digests.SHA256_PREFIX).take(16)
        return "cp-$hex"
    }
}
