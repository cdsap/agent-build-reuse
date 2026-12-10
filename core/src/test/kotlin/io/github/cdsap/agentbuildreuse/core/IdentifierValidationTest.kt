package io.github.cdsap.agentbuildreuse.core

import io.github.cdsap.agentbuildreuse.core.validation.Identifiers
import io.github.cdsap.agentbuildreuse.core.validation.InvalidIdentifierException
import io.github.cdsap.agentbuildreuse.core.validation.InvalidLogicalPathException
import io.github.cdsap.agentbuildreuse.core.validation.InvalidNamespaceException
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertThrows
import org.junit.jupiter.api.Test

class IdentifierValidationTest {

    @Test
    fun `valid identifiers pass`() {
        assertEquals("cdsap/agent-build-reuse", Identifiers.requireValidRepositoryId("cdsap/agent-build-reuse"))
        assertEquals("ci-prod.1", Identifiers.requireValidNamespace("ci-prod.1"))
        assertEquals("app/build/classes/java/main", Identifiers.requireValidLogicalPath("app/build/classes/java/main"))
    }

    @Test
    fun `invalid namespaces are rejected`() {
        listOf("", " ", "../escape", "a/b", "a\\b", "UPPER", "has space", "-leading-dash").forEach { bad ->
            assertThrows(InvalidNamespaceException::class.java, {
                Identifiers.requireValidNamespace(bad)
            }, "Expected rejection for namespace '$bad'")
        }
    }

    @Test
    fun `invalid repository IDs are rejected`() {
        listOf("", "../repo", "a/b/c", "/leading", "trailing/", "owner\\repo").forEach { bad ->
            assertThrows(InvalidIdentifierException::class.java, {
                Identifiers.requireValidRepositoryId(bad)
            }, "Expected rejection for repositoryId '$bad'")
        }
    }

    @Test
    fun `traversal and absolute logical paths are rejected`() {
        listOf(
            "",
            "/etc/passwd",
            "../secret",
            "app/../../escape",
            "app/./file",
            "app\\build\\out",
            "C:/windows/path",
            "app//double-slash"
        ).forEach { bad ->
            assertThrows(InvalidLogicalPathException::class.java, {
                Identifiers.requireValidLogicalPath(bad)
            }, "Expected rejection for logical path '$bad'")
        }
    }
}
