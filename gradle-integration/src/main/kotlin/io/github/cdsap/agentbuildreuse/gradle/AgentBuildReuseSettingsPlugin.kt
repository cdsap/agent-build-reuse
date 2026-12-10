package io.github.cdsap.agentbuildreuse.gradle

import io.github.cdsap.agentbuildreuse.core.model.SchemaVersions
import org.gradle.api.Plugin
import org.gradle.api.initialization.Settings

/**
 * Versioned boundary between the CLI coordinator and the Gradle settings plugin.
 * Invocation tracking and build-cache staging implementations land in ABR-04 and ABR-05.
 */
object GradleIntegrationProtocol {
    const val SCHEMA_VERSION: Int = SchemaVersions.V1
    const val SESSION_ID_PROPERTY: String = "agentBuildReuse.sessionId"
    const val INVOCATION_ID_PROPERTY: String = "agentBuildReuse.invocationId"
    const val JOURNAL_DIR_PROPERTY: String = "agentBuildReuse.journalDir"
}

class AgentBuildReuseSettingsPlugin : Plugin<Settings> {
    override fun apply(settings: Settings) {
        // Bootstrap registration; event capture (ABR-04) and staging cache (ABR-05) wire here.
    }
}
