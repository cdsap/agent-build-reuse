package io.github.cdsap.agentbuildreuse.core

import org.junit.jupiter.api.Assertions.assertThrows
import org.junit.jupiter.api.Test

class CoreBoundaryTest {

    @Test
    fun `core has no Gradle runtime dependency`() {
        assertThrows(ClassNotFoundException::class.java) {
            Class.forName("org.gradle.api.Project")
        }
    }
}
