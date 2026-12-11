package io.github.cdsap.agentbuildreuse.testevidence

import io.github.cdsap.agentbuildreuse.core.digest.Digests
import io.github.cdsap.agentbuildreuse.core.json.CanonicalJson
import io.github.cdsap.agentbuildreuse.core.model.SchemaVersions
import io.github.cdsap.agentbuildreuse.core.model.SourceState
import kotlinx.serialization.Serializable
import java.nio.file.Files
import java.nio.file.Path
import java.util.Locale

@Serializable
enum class TestEvidenceStatus {
    PASSED,
    FAILED,
    SKIPPED,
    INCOMPLETE
}

@Serializable
enum class TestEvidenceScope {
    FULL_CLASS,
    PARTIAL_CLASS
}

@Serializable
enum class TestRejectionReason {
    NO_EVIDENCE,
    SOURCE_MISMATCH,
    CONTEXT_MISMATCH,
    ENVIRONMENT_MISMATCH,
    EXPIRED,
    FAILED,
    SKIPPED,
    INCOMPLETE,
    PARTIAL_CLASS,
    NESTED_CLASS,
    UNTRUSTED,
    MALFORMED,
    EXPLICIT_CONSUMER_TEST_SELECTION,
    FORCE_RUN,
    DRY_RUN
}

@Serializable
data class HardenedTestClassEvidence(
    val className: String,
    val status: TestEvidenceStatus,
    val scope: TestEvidenceScope,
    val sequence: Long,
    val tests: Int = 0,
    val failures: Int = 0,
    val errors: Int = 0,
    val skipped: Int = 0,
    val durationMs: Long = 0,
    val recordedAt: String
)

@Serializable
data class HardenedTestEvidenceManifest(
    val schemaVersion: Int = SchemaVersions.V1,
    val repositoryId: String,
    val namespace: String = "default",
    val checkpointId: String? = null,
    val sourceState: SourceState,
    val projectPath: String,
    val testTaskPath: String,
    val contextFingerprint: String,
    val environmentFingerprint: String,
    val createdAt: String,
    val tests: List<HardenedTestClassEvidence>
)

@Serializable
data class TestReuseResolution(
    val schemaVersion: Int = SchemaVersions.V1,
    val mode: String,
    val reusedClasses: List<String> = emptyList(),
    val wouldReuseClasses: List<String> = emptyList(),
    val rejectedClasses: Map<String, TestRejectionReason> = emptyMap(),
    val disableTaskCachePush: Boolean = false
)

/**
 * Portable, order-sensitive test context fingerprinting.
 * Replaces absolute-path classpath hashing from agent-test-reuse v0.1.0 so fresh workspaces at
 * different paths produce identical fingerprints while preserving sensitivity to classpath order,
 * actual dependency bytes, toolchain, and test configuration.
 */
object PortableTestContextHasher {

    fun hashOrderedClasspath(entries: List<Path>): String {
        val parts = entries.mapIndexed { index, path ->
            val logicalName = path.fileName?.toString() ?: "entry-$index"
            val contentDigest = when {
                Files.isRegularFile(path) -> Digests.sha256File(path)
                Files.isDirectory(path) -> Digests.sha256RelativeDirectory(path)
                else -> "missing"
            }
            "$index|$logicalName|$contentDigest"
        }
        return Digests.sha256Parts(parts)
    }

    fun computeContextFingerprint(
        sourceState: SourceState,
        projectPath: String,
        testTaskPath: String,
        orderedClasspath: List<Path>,
        testClassesDirs: List<Path>,
        javaMajor: String,
        javaVendor: String,
        osFamily: String,
        osArch: String,
        testFramework: String,
        jvmArgs: List<String>,
        systemProperties: Map<String, String>,
        filterExcludes: Set<String>,
        extraEnvironment: Map<String, String> = emptyMap()
    ): Pair<String, String> {
        val envMap = linkedMapOf(
            "javaMajor" to javaMajor,
            "javaVendor" to javaVendor,
            "osFamily" to osFamily.lowercase(Locale.US),
            "osArch" to osArch.lowercase(Locale.US)
        )
        extraEnvironment.forEach { (k, v) -> envMap["extra:$k"] = Digests.sha256(v) }
        val envFingerprint = CanonicalJson.fingerprintOfMap(envMap)

        val redactedSysProps = systemProperties.entries
            .sortedBy { it.key }
            .joinToString(",") { (k, v) -> "$k=${hashIfSensitive(k, v)}" }

        val configMap = linkedMapOf(
            "testFramework" to testFramework,
            "jvmArgs" to jvmArgs.joinToString("\u0000"),
            "systemProperties" to redactedSysProps,
            "filterExcludes" to filterExcludes.sorted().joinToString(",")
        )
        val configFingerprint = CanonicalJson.fingerprintOfMap(configMap)

        val classpathFingerprint = hashOrderedClasspath(orderedClasspath)
        val testClassesFingerprint = hashOrderedClasspath(testClassesDirs)

        val contextFingerprint = Digests.sha256Parts(
            listOf(
                SchemaVersions.V1.toString(),
                sourceState.gitTreeSha ?: "no-tree",
                sourceState.externalInputsDigest,
                projectPath,
                testTaskPath,
                classpathFingerprint,
                testClassesFingerprint,
                configFingerprint,
                envFingerprint
            )
        )
        return contextFingerprint to envFingerprint
    }

    private fun hashIfSensitive(key: String, value: String): String {
        val lower = key.lowercase(Locale.US)
        val sensitive = listOf("password", "token", "secret", "auth", "credential", "key").any { lower.contains(it) }
        return if (sensitive) Digests.sha256(value) else value
    }
}
