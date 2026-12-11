package io.github.cdsap.agentbuildreuse.testevidence

import io.github.cdsap.agentbuildreuse.core.json.CanonicalJson
import io.github.cdsap.agentbuildreuse.core.model.SchemaVersions
import io.github.cdsap.agentbuildreuse.core.model.SourceState
import io.github.cdsap.agentbuildreuse.core.storage.BlobStore
import org.w3c.dom.Element
import java.nio.charset.StandardCharsets
import java.nio.file.AtomicMoveNotSupportedException
import java.nio.file.Files
import java.nio.file.Path
import java.nio.file.StandardCopyOption
import java.time.Instant
import javax.xml.parsers.DocumentBuilderFactory

/**
 * Parses JUnit XML bound strictly to a specific execution window (`mtime >= executionStartEpochMs`)
 * so stale XML files left over from earlier builds can never manufacture passing attestations.
 */
class FreshJUnitXmlEvidenceParser {

    fun parseFreshReports(
        xmlFiles: Iterable<Path>,
        executionStartEpochMs: Long,
        sequence: Long,
        selection: SelectionAnalysis,
        recordedAt: String = Instant.now().toString()
    ): List<HardenedTestClassEvidence> {
        if (selection.kind != SelectionKind.NONE && selection.kind != SelectionKind.FULL_CLASS) {
            // Method, wildcard, or ambiguous selections can never produce FULL_CLASS passing attestations
            return emptyList()
        }

        val aggregates = linkedMapOf<String, Aggregate>()
        val factory = DocumentBuilderFactory.newInstance().apply {
            isNamespaceAware = false
            setFeature("http://apache.org/xml/features/disallow-doctype-decl", true)
        }

        for (file in xmlFiles) {
            if (!Files.isRegularFile(file)) continue
            val mtime = Files.getLastModifiedTime(file).toMillis()
            if (mtime < executionStartEpochMs) {
                // Stale XML from a previous invocation — ignore completely!
                continue
            }
            val doc = factory.newDocumentBuilder().parse(file.toFile())
            val cases = doc.getElementsByTagName("testcase")
            for (i in 0 until cases.length) {
                val el = cases.item(i) as Element
                val className = el.getAttribute("classname").ifBlank { el.getAttribute("class") }
                if (className.isBlank()) continue
                val agg = aggregates.getOrPut(className) { Aggregate(className) }
                agg.tests += 1
                val timeSec = el.getAttribute("time").toDoubleOrNull() ?: 0.0
                agg.durationMs += (timeSec * 1000.0).toLong()
                when {
                    el.getElementsByTagName("failure").length > 0 -> agg.failures += 1
                    el.getElementsByTagName("error").length > 0 -> agg.errors += 1
                    el.getElementsByTagName("skipped").length > 0 -> agg.skipped += 1
                }
            }
        }

        return aggregates.values.map { agg ->
            val scope = if (selection.kind == SelectionKind.FULL_CLASS &&
                selection.selectedClasses.none { selected ->
                    agg.className == selected || agg.className.endsWith(".$selected")
                }
            ) {
                TestEvidenceScope.PARTIAL_CLASS
            } else {
                TestEvidenceScope.FULL_CLASS
            }
            val status = when {
                agg.failures > 0 || agg.errors > 0 -> TestEvidenceStatus.FAILED
                agg.skipped > 0 -> TestEvidenceStatus.SKIPPED
                agg.tests == 0 -> TestEvidenceStatus.INCOMPLETE
                else -> TestEvidenceStatus.PASSED
            }
            HardenedTestClassEvidence(
                className = agg.className,
                status = status,
                scope = scope,
                sequence = sequence,
                tests = agg.tests,
                failures = agg.failures,
                errors = agg.errors,
                skipped = agg.skipped,
                durationMs = agg.durationMs,
                recordedAt = recordedAt
            )
        }.sortedBy { it.className }
    }

    private class Aggregate(val className: String) {
        var tests = 0
        var failures = 0
        var errors = 0
        var skipped = 0
        var durationMs = 0L
    }
}

/**
 * Hardened evidence merger and resolver fixing the correctness defects in agent-test-reuse v0.1.0:
 * - Retains FAILED/SKIPPED/INCOMPLETE observations so a later failure ALWAYS invalidates an earlier pass!
 * - Uses unique temporary files and atomic publication (no fixed `.tmp` collisions).
 * - Never leaves stale exclusion manifests active when evidence is removed or mode changes.
 * - Sets `disableTaskCachePush = true` whenever tests are skipped so partial test execution
 *   cannot pollute the shared native Gradle build cache!
 */
class HardenedTestEvidenceManager(
    private val evidenceRoot: Path,
    private val blobStore: BlobStore? = null
) : TestEvidenceAdapter {

    private val attachmentsDir: Path = evidenceRoot.resolve("checkpoint-attachments")

    fun publishAndMerge(incoming: HardenedTestEvidenceManifest): HardenedTestEvidenceManifest {
        val target = manifestPath(incoming.repositoryId, incoming.namespace, incoming.contextFingerprint, incoming.testTaskPath)
        Files.createDirectories(target.parent)

        val merged = if (Files.isRegularFile(target)) {
            val existing = CanonicalJson.decodeVersioned(
                HardenedTestEvidenceManifest.serializer(),
                Files.readString(target, StandardCharsets.UTF_8),
                SchemaVersions.V1
            )
            merge(existing, incoming)
        } else {
            incoming.copy(tests = incoming.tests.sortedBy { it.className })
        }

        val canonical = CanonicalJson.encodeCanonical(HardenedTestEvidenceManifest.serializer(), merged)
        writeAtomically(target, canonical)
        blobStore?.put(canonical.toByteArray(StandardCharsets.UTF_8))
        return merged
    }

    fun removeEvidence(repositoryId: String, namespace: String, contextFingerprint: String, testTaskPath: String) {
        val target = manifestPath(repositoryId, namespace, contextFingerprint, testTaskPath)
        Files.deleteIfExists(target)
    }

    fun resolve(
        repositoryId: String,
        namespace: String,
        sourceState: SourceState,
        testTaskPath: String,
        contextFingerprint: String,
        environmentFingerprint: String,
        localClassNames: Set<String>,
        maxEvidenceAgeMs: Long = 24L * 60L * 60L * 1000L,
        allowNestedClasses: Boolean = false,
        explicitConsumerSelection: Boolean = false,
        dryRun: Boolean = false,
        forceRun: Boolean = false,
        enabled: Boolean = false
    ): TestReuseResolution {
        if (!enabled) {
            return TestReuseResolution(mode = "DISABLED", disableTaskCachePush = false)
        }
        if (forceRun) {
            return TestReuseResolution(mode = "RUN_ALL", disableTaskCachePush = false)
        }
        if (explicitConsumerSelection) {
            return TestReuseResolution(
                mode = "RUN_ALL",
                rejectedClasses = localClassNames.associateWith { TestRejectionReason.EXPLICIT_CONSUMER_TEST_SELECTION },
                disableTaskCachePush = false
            )
        }

        val target = manifestPath(repositoryId, namespace, contextFingerprint, testTaskPath)
        if (!Files.isRegularFile(target)) {
            return TestReuseResolution(mode = "RUN_ALL", disableTaskCachePush = false)
        }

        val manifest = try {
            CanonicalJson.decodeVersioned(
                HardenedTestEvidenceManifest.serializer(),
                Files.readString(target, StandardCharsets.UTF_8),
                SchemaVersions.V1
            )
        } catch (_: Exception) {
            return TestReuseResolution(
                mode = "RUN_ALL",
                rejectedClasses = localClassNames.associateWith { TestRejectionReason.MALFORMED },
                disableTaskCachePush = false
            )
        }

        val globalReject = when {
            manifest.repositoryId != repositoryId || manifest.namespace != namespace -> TestRejectionReason.UNTRUSTED
            manifest.sourceState.gitTreeSha != sourceState.gitTreeSha ||
                manifest.sourceState.externalInputsDigest != sourceState.externalInputsDigest -> TestRejectionReason.SOURCE_MISMATCH
            manifest.contextFingerprint != contextFingerprint -> TestRejectionReason.CONTEXT_MISMATCH
            manifest.environmentFingerprint != environmentFingerprint -> TestRejectionReason.ENVIRONMENT_MISMATCH
            isExpired(manifest.createdAt, maxEvidenceAgeMs) -> TestRejectionReason.EXPIRED
            else -> null
        }
        if (globalReject != null) {
            return TestReuseResolution(
                mode = "RUN_ALL",
                rejectedClasses = manifest.tests.associate { it.className to globalReject },
                disableTaskCachePush = false
            )
        }

        val eligible = mutableListOf<String>()
        val rejected = linkedMapOf<String, TestRejectionReason>()

        for (entry in manifest.tests) {
            val reason = when {
                entry.status == TestEvidenceStatus.FAILED -> TestRejectionReason.FAILED
                entry.status == TestEvidenceStatus.SKIPPED -> TestRejectionReason.SKIPPED
                entry.status == TestEvidenceStatus.INCOMPLETE -> TestRejectionReason.INCOMPLETE
                entry.skipped > 0 || entry.failures > 0 || entry.errors > 0 || entry.tests <= 0 -> TestRejectionReason.INCOMPLETE
                entry.scope != TestEvidenceScope.FULL_CLASS -> TestRejectionReason.PARTIAL_CLASS
                !allowNestedClasses && entry.className.contains('$') -> TestRejectionReason.NESTED_CLASS
                localClassNames.isNotEmpty() && entry.className !in localClassNames -> TestRejectionReason.NO_EVIDENCE
                else -> null
            }
            if (reason == null) {
                eligible += entry.className
            } else {
                rejected[entry.className] = reason
            }
        }

        val sortedEligible = eligible.sorted()
        if (dryRun) {
            return TestReuseResolution(
                mode = "DRY_RUN",
                reusedClasses = emptyList(),
                wouldReuseClasses = sortedEligible,
                rejectedClasses = rejected,
                disableTaskCachePush = false
            )
        }
        if (sortedEligible.isEmpty()) {
            return TestReuseResolution(
                mode = "RUN_ALL",
                rejectedClasses = rejected,
                disableTaskCachePush = false
            )
        }
        return TestReuseResolution(
            mode = "REUSE",
            reusedClasses = sortedEligible,
            wouldReuseClasses = sortedEligible,
            rejectedClasses = rejected,
            // CRITICAL: Partial test execution after skipping attested classes MUST NOT push to shared native build cache!
            disableTaskCachePush = true
        )
    }

    override fun attachToCheckpoint(checkpointId: String, reference: TestAttestationReference) {
        val current = resolveReferences(checkpointId).filterNot { it.taskPath == reference.taskPath } + reference
        val file = attachmentsDir.resolve("$checkpointId.json")
        Files.createDirectories(file.parent)
        val wrapper = AttachmentList(references = current.sortedBy { it.taskPath })
        writeAtomically(file, CanonicalJson.encodeCanonical(AttachmentList.serializer(), wrapper))
    }

    override fun resolveReferences(checkpointId: String): List<TestAttestationReference> {
        val file = attachmentsDir.resolve("$checkpointId.json")
        if (!Files.isRegularFile(file)) return emptyList()
        return CanonicalJson.decodeVersioned(
            AttachmentList.serializer(),
            Files.readString(file, StandardCharsets.UTF_8),
            SchemaVersions.V1
        ).references
    }

    private fun manifestPath(
        repositoryId: String,
        namespace: String,
        contextFingerprint: String,
        testTaskPath: String
    ): Path {
        val repoHash = io.github.cdsap.agentbuildreuse.core.digest.Digests.sha256(repositoryId).removePrefix("sha256:")
        val ctx = contextFingerprint.removePrefix("sha256:")
        val safeTask = testTaskPath.replace(':', '_').trimStart('_')
        return evidenceRoot.resolve("v1").resolve(repoHash).resolve(namespace).resolve(ctx).resolve("$safeTask.json")
    }

    private fun isExpired(createdAt: String, maxAgeMs: Long): Boolean {
        if (maxAgeMs <= 0) return false
        return try {
            Instant.now().isAfter(Instant.parse(createdAt).plusMillis(maxAgeMs))
        } catch (_: Exception) {
            true
        }
    }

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

    @kotlinx.serialization.Serializable
    private data class AttachmentList(
        val schemaVersion: Int = SchemaVersions.V1,
        val references: List<TestAttestationReference> = emptyList()
    )

    companion object {
        /**
         * Correctness-first merge semantics: for each test class, the observation with the HIGHER
         * monotonic [HardenedTestClassEvidence.sequence] (breaking ties by `recordedAt`, and preferring
         * failure over pass on identical sequence) WINS. Thus a later FAILED/SKIPPED/INCOMPLETE run
         * always invalidates an earlier PASSED run for the same context.
         */
        fun merge(
            existing: HardenedTestEvidenceManifest,
            incoming: HardenedTestEvidenceManifest
        ): HardenedTestEvidenceManifest {
            val byClass = linkedMapOf<String, HardenedTestClassEvidence>()
            existing.tests.forEach { byClass[it.className] = it }
            incoming.tests.forEach { next ->
                val prev = byClass[next.className]
                byClass[next.className] = when {
                    prev == null -> next
                    next.sequence > prev.sequence -> next
                    next.sequence < prev.sequence -> prev
                    // Same sequence tie-breaker: non-PASSED conservatively overrides PASSED
                    next.status != TestEvidenceStatus.PASSED -> next
                    prev.status != TestEvidenceStatus.PASSED -> prev
                    else -> if (next.recordedAt >= prev.recordedAt) next else prev
                }
            }
            return incoming.copy(
                createdAt = maxOf(existing.createdAt, incoming.createdAt),
                tests = byClass.values.sortedBy { it.className }
            )
        }
    }
}
