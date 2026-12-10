package io.github.cdsap.agentbuildreuse.cli

import io.github.cdsap.agentbuildreuse.core.model.SchemaVersions
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Test

class CliMetadataTest {
    @Test
    fun `cli uses core schema version`() {
        assertEquals(SchemaVersions.V1, CliMetadata.PROTOCOL_VERSION)
    }
}
