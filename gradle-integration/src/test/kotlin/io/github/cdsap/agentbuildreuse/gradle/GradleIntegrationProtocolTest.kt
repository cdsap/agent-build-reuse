package io.github.cdsap.agentbuildreuse.gradle

import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Test

class GradleIntegrationProtocolTest {
    @Test
    fun `protocol uses schema v1`() {
        assertEquals(1, GradleIntegrationProtocol.SCHEMA_VERSION)
    }
}
