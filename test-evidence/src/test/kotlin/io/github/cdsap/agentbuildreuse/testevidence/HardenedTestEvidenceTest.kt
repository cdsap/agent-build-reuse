package io.github.cdsap.agentbuildreuse.testevidence

import io.github.cdsap.agentbuildreuse.core.digest.Digests
import io.github.cdsap.agentbuildreuse.core.model.SourceState
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertFalse
import org.junit.jupiter.api.Assertions.assertNotEquals
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test
import org.junit.jupiter.api.io.TempDir
import java.nio.file.Files
import java.nio.file.Path
import java.nio.file.attribute.FileTime
import java.time.Instant

class HardenedTestEvidenceTest {

    private fun sampleSource(tree: String = "a".repeat(40)) = SourceState(
        gitTreeSha = tree,
        headCommitSha = tree,
        externalInputsDigest = Digests.sha256("none")
    )

    @Test
    fun `portable context fingerprint matches across different checkout paths and changes on classpath order or dependency byte`(@TempDir temp: Path) {
        val ws1 = temp.resolve("agent-machine/repo")
        val ws2 = temp.resolve("ci-runner/different/path")
        listOf(ws1, ws2).forEach { ws ->
            Files.createDirectories(ws.resolve("libs"))
            Files.createDirectories(ws.resolve("classes/com/example"))
            Files.writeString(ws.resolve("libs/a.jar"), "jar-a")
            Files.writeString(ws.resolve("libs/b.jar"), "jar-b")
            Files.writeString(ws.resolve("classes/com/example/FooTest.class"), "bytecode")
        }

        val (ctx1, env1) = PortableTestContextHasher.computeContextFingerprint(
            sourceState = sampleSource(),
            projectPath = ":app",
            testTaskPath = ":app:test",
            orderedClasspath = listOf(ws1.resolve("libs/a.jar"), ws1.resolve("libs/b.jar")),
            testClassesDirs = listOf(ws1.resolve("classes")),
            javaMajor = "17",
            javaVendor = "Temurin",
            osFamily = "linux",
            osArch = "amd64",
            testFramework = "JUnitPlatform",
            jvmArgs = listOf("-Xmx1g"),
            systemProperties = mapOf("env" to "test"),
            filterExcludes = emptySet()
        )
        val (ctx2, env2) = PortableTestContextHasher.computeContextFingerprint(
            sourceState = sampleSource(),
            projectPath = ":app",
            testTaskPath = ":app:test",
            orderedClasspath = listOf(ws2.resolve("libs/a.jar"), ws2.resolve("libs/b.jar")),
            testClassesDirs = listOf(ws2.resolve("classes")),
            javaMajor = "17",
            javaVendor = "Temurin",
            osFamily = "linux",
            osArch = "amd64",
            testFramework = "JUnitPlatform",
            jvmArgs = listOf("-Xmx1g"),
            systemProperties = mapOf("env" to "test"),
            filterExcludes = emptySet()
        )
        assertEquals(ctx1, ctx2, "Identical build across different checkout paths must produce identical contextFingerprint")
        assertEquals(env1, env2)

        // Swapping classpath order MUST change contextFingerprint!
        val (ctxReordered, _) = PortableTestContextHasher.computeContextFingerprint(
            sourceState = sampleSource(),
            projectPath = ":app",
            testTaskPath = ":app:test",
            orderedClasspath = listOf(ws2.resolve("libs/b.jar"), ws2.resolve("libs/a.jar")),
            testClassesDirs = listOf(ws2.resolve("classes")),
            javaMajor = "17",
            javaVendor = "Temurin",
            osFamily = "linux",
            osArch = "amd64",
            testFramework = "JUnitPlatform",
            jvmArgs = listOf("-Xmx1g"),
            systemProperties = mapOf("env" to "test"),
            filterExcludes = emptySet()
        )
        assertNotEquals(ctx1, ctxReordered)

        // Modifying dependency byte MUST change contextFingerprint!
        Files.writeString(ws2.resolve("libs/a.jar"), "jar-a-modified")
        val (ctxModifiedDep, _) = PortableTestContextHasher.computeContextFingerprint(
            sourceState = sampleSource(),
            projectPath = ":app",
            testTaskPath = ":app:test",
            orderedClasspath = listOf(ws2.resolve("libs/a.jar"), ws2.resolve("libs/b.jar")),
            testClassesDirs = listOf(ws2.resolve("classes")),
            javaMajor = "17",
            javaVendor = "Temurin",
            osFamily = "linux",
            osArch = "amd64",
            testFramework = "JUnitPlatform",
            jvmArgs = listOf("-Xmx1g"),
            systemProperties = mapOf("env" to "test"),
            filterExcludes = emptySet()
        )
        assertNotEquals(ctx1, ctxModifiedDep)
    }

    @Test
    fun `selection analyzer preserves full class names and rejects methods, wildcards, and excludes`() {
        val analyzer = HardenedTestSelectionAnalyzer()

        val exact = analyzer.analyze(listOf("com.example.FooTest"), emptySet(), emptySet())
        assertEquals(SelectionKind.FULL_CLASS, exact.kind)
        assertEquals(setOf("com.example.FooTest"), exact.selectedClasses)

        assertEquals(SelectionKind.METHOD, analyzer.analyze(listOf("com.example.FooTest.testOne"), emptySet(), emptySet()).kind)
        assertEquals(SelectionKind.METHOD, analyzer.analyze(listOf("com.example.FooTest#testOne"), emptySet(), emptySet()).kind)
        assertEquals(SelectionKind.WILDCARD, analyzer.analyze(listOf("com.example.*"), emptySet(), emptySet()).kind)
        assertEquals(SelectionKind.AMBIGUOUS, analyzer.analyze(listOf("com.example.FooTest"), emptySet(), setOf("*SlowTest")).kind)
    }

    @Test
    fun `pass followed by failure cannot be reused, stale XML is ignored, and reuse disables native cache push`(@TempDir temp: Path) {
        val parser = FreshJUnitXmlEvidenceParser()
        val xmlDir = temp.resolve("xml")
        Files.createDirectories(xmlDir)

        val now = System.currentTimeMillis()
        val staleXml = xmlDir.resolve("TEST-com.example.StaleTest.xml")
        Files.writeString(
            staleXml,
            """<testsuite><testcase classname="com.example.StaleTest" name="oldPass" time="0.1"/></testsuite>"""
        )
        Files.setLastModifiedTime(staleXml, FileTime.fromMillis(now - 60_000))

        val freshXml = xmlDir.resolve("TEST-com.example.FooTest.xml")
        Files.writeString(
            freshXml,
            """<testsuite><testcase classname="com.example.FooTest" name="ok" time="0.2"/></testsuite>"""
        )
        Files.setLastModifiedTime(freshXml, FileTime.fromMillis(now + 1000))

        val parsed1 = parser.parseFreshReports(
            listOf(staleXml, freshXml),
            executionStartEpochMs = now,
            sequence = 1L,
            selection = SelectionAnalysis(SelectionKind.FULL_CLASS, setOf("com.example.FooTest"))
        )
        assertEquals(listOf("com.example.FooTest"), parsed1.map { it.className }, "Stale XML must be ignored")
        assertEquals(TestEvidenceStatus.PASSED, parsed1.single().status)

        val manager = HardenedTestEvidenceManager(temp.resolve("evidence"))
        val src = sampleSource()
        val ctxFp = Digests.sha256("ctx-1")
        val envFp = Digests.sha256("env-1")

        // Publish passing evidence (seq 1)
        manager.publishAndMerge(
            HardenedTestEvidenceManifest(
                repositoryId = "cdsap/demo",
                sourceState = src,
                projectPath = ":app",
                testTaskPath = ":app:test",
                contextFingerprint = ctxFp,
                environmentFingerprint = envFp,
                createdAt = Instant.now().toString(),
                tests = parsed1
            )
        )

        // Disabled by default in MVP
        val disabled = manager.resolve("cdsap/demo", "default", src, ":app:test", ctxFp, envFp, setOf("com.example.FooTest"))
        assertEquals("DISABLED", disabled.mode)
        assertTrue(disabled.reusedClasses.isEmpty())

        // Dry-run reports wouldReuseClasses without skipping or disabling build cache push
        val dryRun = manager.resolve("cdsap/demo", "default", src, ":app:test", ctxFp, envFp, setOf("com.example.FooTest"), dryRun = true, enabled = true)
        assertEquals("DRY_RUN", dryRun.mode)
        assertTrue(dryRun.reusedClasses.isEmpty())
        assertEquals(listOf("com.example.FooTest"), dryRun.wouldReuseClasses)
        assertFalse(dryRun.disableTaskCachePush)

        // Active reuse skips FooTest AND marks disableTaskCachePush = true to protect shared full-suite cache!
        val active = manager.resolve("cdsap/demo", "default", src, ":app:test", ctxFp, envFp, setOf("com.example.FooTest"), enabled = true)
        assertEquals("REUSE", active.mode)
        assertEquals(listOf("com.example.FooTest"), active.reusedClasses)
        assertTrue(active.disableTaskCachePush, "Test tasks skipping classes MUST NOT push partial results to shared native build cache")

        // Later failure (seq 2) for the same class MUST invalidate the earlier pass!
        val failXml = xmlDir.resolve("TEST-com.example.FooTest-fail.xml")
        Files.writeString(
            failXml,
            """<testsuite><testcase classname="com.example.FooTest" name="ok" time="0.2"><failure message="boom"/></testcase></testsuite>"""
        )
        Files.setLastModifiedTime(failXml, FileTime.fromMillis(now + 2000))
        val parsedFail = parser.parseFreshReports(listOf(failXml), now, sequence = 2L, selection = SelectionAnalysis(SelectionKind.NONE))
        manager.publishAndMerge(
            HardenedTestEvidenceManifest(
                repositoryId = "cdsap/demo",
                sourceState = src,
                projectPath = ":app",
                testTaskPath = ":app:test",
                contextFingerprint = ctxFp,
                environmentFingerprint = envFp,
                createdAt = Instant.now().toString(),
                tests = parsedFail
            )
        )

        val afterFailure = manager.resolve("cdsap/demo", "default", src, ":app:test", ctxFp, envFp, setOf("com.example.FooTest"), enabled = true)
        assertEquals("RUN_ALL", afterFailure.mode)
        assertTrue(afterFailure.reusedClasses.isEmpty(), "A pass followed by a failure must NEVER be reused")
        assertEquals(TestRejectionReason.FAILED, afterFailure.rejectedClasses["com.example.FooTest"])

        // Removing external evidence immediately produces RUN_ALL with empty exclusions
        manager.removeEvidence("cdsap/demo", "default", ctxFp, ":app:test")
        val afterRemoval = manager.resolve("cdsap/demo", "default", src, ":app:test", ctxFp, envFp, setOf("com.example.FooTest"), enabled = true)
        assertEquals("RUN_ALL", afterRemoval.mode)
        assertTrue(afterRemoval.reusedClasses.isEmpty())

        // Checkpoint attachment round-trip
        val ref = TestAttestationReference(checkpointId = "cp-1", taskPath = ":app:test", manifestDigest = Digests.sha256("m"), eligibleClassCount = 1)
        manager.attachToCheckpoint("cp-1", ref)
        assertEquals(listOf(ref), manager.resolveReferences("cp-1"))
    }
}
