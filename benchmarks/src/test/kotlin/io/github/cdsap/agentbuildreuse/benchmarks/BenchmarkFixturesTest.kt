package io.github.cdsap.agentbuildreuse.benchmarks

import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test
import java.nio.file.Files
import java.nio.file.Path

class BenchmarkFixturesTest {

    @Test
    fun `jvm and android fixtures, spike scripts, and measured JVM results exist and compile cleanly`() {
        val projectDir = Path.of(System.getProperty("user.dir"))
        val benchmarksRoot = if (Files.exists(projectDir.resolve("fixtures"))) {
            projectDir
        } else {
            projectDir.resolve("benchmarks")
        }
        val repoRoot = benchmarksRoot.parent

        assertTrue(Files.isRegularFile(benchmarksRoot.resolve("fixtures/jvm-multi-module/settings.gradle.kts")))
        assertTrue(Files.isRegularFile(benchmarksRoot.resolve("fixtures/android-multi-module/settings.gradle.kts")))
        assertTrue(Files.isRegularFile(benchmarksRoot.resolve("scripts/http_cache_server.py")))
        assertTrue(Files.isRegularFile(benchmarksRoot.resolve("scripts/run_abr02_spike.py")))
        assertTrue(Files.isRegularFile(benchmarksRoot.resolve("scripts/render_abr02_report.py")))
        assertTrue(Files.isRegularFile(benchmarksRoot.resolve("scripts/run_projectgenerator_benchmark.py")))
        assertTrue(Files.isRegularFile(benchmarksRoot.resolve("docker/Dockerfile.jvm")))
        assertTrue(Files.isRegularFile(benchmarksRoot.resolve("docker/Dockerfile.android")))
        assertTrue(Files.isRegularFile(benchmarksRoot.resolve("results/abr02-jvm-raw.json")))
        assertTrue(Files.isRegularFile(benchmarksRoot.resolve("results/abr02-jvm-summary.csv")))
        assertTrue(Files.isRegularFile(benchmarksRoot.resolve("results/abr13-pg-jvm-25m-raw.json")))
        assertTrue(Files.isRegularFile(benchmarksRoot.resolve("results/abr13-pg-jvm-25m-summary.csv")))
        assertTrue(Files.isRegularFile(benchmarksRoot.resolve("results/abr13-pg-jvm-25m-report.md")))
        assertTrue(Files.isRegularFile(benchmarksRoot.resolve("results/abr13-linux-pg-jvm-25m-raw.json")))
        assertTrue(Files.isRegularFile(benchmarksRoot.resolve("results/abr13-linux-pg-jvm-25m-summary.csv")))
        assertTrue(Files.isRegularFile(benchmarksRoot.resolve("results/abr13-linux-pg-android-20m-raw.json")))
        assertTrue(Files.isRegularFile(benchmarksRoot.resolve("results/abr13-linux-pg-android-20m-summary.csv")))
        assertTrue(Files.isRegularFile(repoRoot.resolve("docs/benchmarks/abr-02-incremental-transfer-spike.md")))
        assertTrue(Files.isRegularFile(repoRoot.resolve("docs/benchmarks/abr-13-projectgenerator-scale-benchmarks.md")))

        // Validate Python benchmark scripts compile with zero syntax errors
        val proc = ProcessBuilder(
            "python3", "-m", "py_compile",
            benchmarksRoot.resolve("scripts/http_cache_server.py").toString(),
            benchmarksRoot.resolve("scripts/run_abr02_spike.py").toString(),
            benchmarksRoot.resolve("scripts/render_abr02_report.py").toString(),
            benchmarksRoot.resolve("scripts/run_projectgenerator_benchmark.py").toString()
        ).redirectErrorStream(true).start()
        val output = proc.inputStream.bufferedReader().readText()
        assertEquals(0, proc.waitFor(), "Python script syntax check failed: $output")
    }
}
