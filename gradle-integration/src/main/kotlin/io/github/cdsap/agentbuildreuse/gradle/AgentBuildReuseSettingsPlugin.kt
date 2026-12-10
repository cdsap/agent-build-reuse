package io.github.cdsap.agentbuildreuse.gradle

import io.github.cdsap.agentbuildreuse.core.model.SchemaVersions
import org.gradle.api.Plugin
import org.gradle.api.initialization.Settings
import org.gradle.build.event.BuildEventsListenerRegistry
import javax.inject.Inject

/**
 * Versioned boundary between the CLI coordinator and the Gradle settings plugin.
 */
object GradleIntegrationProtocol {
    const val SCHEMA_VERSION: Int = SchemaVersions.V1
    const val ENABLED_PROPERTY: String = "agentBuildReuse.enabled"
    const val SESSION_ID_PROPERTY: String = "agentBuildReuse.sessionId"
    const val INVOCATION_ID_PROPERTY: String = "agentBuildReuse.invocationId"
    const val JOURNAL_DIR_PROPERTY: String = "agentBuildReuse.journalDir"
    const val SERVICE_NAME: String = "agentBuildReuseInvocationJournal"
}

abstract class AgentBuildReuseSettingsPlugin @Inject constructor(
    private val buildEventsListenerRegistry: BuildEventsListenerRegistry
) : Plugin<Settings> {

    override fun apply(settings: Settings) {
        val enabled = settings.providers
            .gradleProperty(GradleIntegrationProtocol.ENABLED_PROPERTY)
            .map { it.equals("true", ignoreCase = true) }
            .orElse(true)
            .get()
        if (!enabled) return

        val defaultJournalDir = settings.rootDir.resolve(".agent-build-reuse/journal").absolutePath
        val journalDirProvider = settings.providers
            .gradleProperty(GradleIntegrationProtocol.JOURNAL_DIR_PROPERTY)
            .orElse(defaultJournalDir)
        val sessionIdProvider = settings.providers
            .gradleProperty(GradleIntegrationProtocol.SESSION_ID_PROPERTY)
            .orElse("default")
        val buildIdentity = settings.rootProject.name

        val serviceProvider = settings.gradle.sharedServices.registerIfAbsent(
            GradleIntegrationProtocol.SERVICE_NAME,
            InvocationJournalBuildService::class.java
        ) { spec ->
            spec.parameters.journalDir.set(journalDirProvider)
            spec.parameters.sessionId.set(sessionIdProvider)
            spec.parameters.buildIdentity.set(buildIdentity)
        }

        buildEventsListenerRegistry.onTaskCompletion(serviceProvider)
    }
}
