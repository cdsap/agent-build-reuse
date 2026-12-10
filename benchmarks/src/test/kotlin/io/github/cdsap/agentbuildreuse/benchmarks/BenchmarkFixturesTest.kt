package io.github.cdsap.agentbuildreuse.benchmarks

import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test
import java.nio.file.Files
import java.nio.file.Path

class BenchmarkFixturesTest {

    @Test
    fun `jvm and android fixtures and spike harness scripts exist`() {
        val projectDir = Path.of(System.getProperty("user.dir"))
        val benchmarksRoot = if (Files.exists(projectDir.resolve("fixtures"))) {
            projectDir
        } else {
            projectDir.resolve("benchmarks")
        }

        assertTrue(Files.isRegularFile(benchmarksRoot.resolve("fixtures/jvm-multi-module/settings.gradle.kts")))
        assertTrue(Files.isRegularFile(benchmarksRoot.resolve("fixtures/android-multi-module/settings.gradle.kts")))
        assertTrue(Files.isRegularFile(benchmarksRoot.resolve("scripts/http_cache_server.py")))
        assertTrue(Files.isRegularFile(benchmarksRoot.resolve("scripts/run_abr02_spike.py")))
        assertTrue(Files.isRegularFile(benchmarksRoot.resolve("docker/Dockerfile.jvm")))
        assertTrue(Files.isRegularFile(benchmarksRoot.resolve("docker/Dockerfile.android")))
    }
}
