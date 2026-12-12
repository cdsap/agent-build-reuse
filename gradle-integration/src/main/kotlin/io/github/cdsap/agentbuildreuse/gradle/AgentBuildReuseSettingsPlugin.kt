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
    const val STAGING_CACHE_ENABLED_PROPERTY: String = "agentBuildReuse.stagingCache.enabled"
    const val STAGING_CACHE_DIR_PROPERTY: String = "agentBuildReuse.stagingCache.dir"
    const val UPSTREAM_CACHE_URL_PROPERTY: String = "agentBuildReuse.stagingCache.upstreamUrl"
    const val UPSTREAM_AUTH_TOKEN_PROPERTY: String = "agentBuildReuse.stagingCache.upstreamToken"
    const val UPSTREAM_AUTH_TOKEN_ENV: String = "AGENT_BUILD_REUSE_UPSTREAM_TOKEN"
    const val RETAIN_UPSTREAM_PROPERTY: String = "agentBuildReuse.stagingCache.retainUpstreamLocally"
    const val KEY_ATTRIBUTION_ENABLED_PROPERTY: String = "agentBuildReuse.keyAttribution.enabled"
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

        val keyAttributionEnabled = settings.providers
            .gradleProperty(GradleIntegrationProtocol.KEY_ATTRIBUTION_ENABLED_PROPERTY)
            .map { it.equals("true", ignoreCase = true) }
            .orElse(false)
            .get()
        if (keyAttributionEnabled) {
            VersionGatedBuildOpKeyAttribution.tryRegister(
                settings = settings,
                journalDir = java.nio.file.Path.of(journalDirProvider.get()),
                sessionId = sessionIdProvider.get()
            )
        }

        val stagingEnabled = settings.providers
            .gradleProperty(GradleIntegrationProtocol.STAGING_CACHE_ENABLED_PROPERTY)
            .map { it.equals("true", ignoreCase = true) }
            .orElse(false)
            .get()

        if (stagingEnabled) {
            val defaultStagingDir = settings.rootDir.resolve(".agent-build-reuse/staging-cache").absolutePath
            val stagingDirValue = settings.providers
                .gradleProperty(GradleIntegrationProtocol.STAGING_CACHE_DIR_PROPERTY)
                .orElse(defaultStagingDir)
                .get()
            val upstreamUrlValue = settings.providers
                .gradleProperty(GradleIntegrationProtocol.UPSTREAM_CACHE_URL_PROPERTY)
                .orNull
            val upstreamAuthHeaderValue = settings.providers
                .gradleProperty(GradleIntegrationProtocol.UPSTREAM_AUTH_TOKEN_PROPERTY)
                .orElse(settings.providers.environmentVariable(GradleIntegrationProtocol.UPSTREAM_AUTH_TOKEN_ENV))
                .orNull
                ?.trim()
                ?.takeIf { it.isNotEmpty() }
                ?.let { token ->
                    if (token.startsWith("Bearer ", ignoreCase = true) || token.startsWith("Basic ", ignoreCase = true)) {
                        token
                    } else {
                        "Bearer $token"
                    }
                }
            val retainUpstreamValue = settings.providers
                .gradleProperty(GradleIntegrationProtocol.RETAIN_UPSTREAM_PROPERTY)
                .map { it.equals("true", ignoreCase = true) }
                .orElse(false)
                .get()
            val journalDirValue = journalDirProvider.get()
            val sessionIdValue = sessionIdProvider.get()

            settings.buildCache.registerBuildCacheService(
                StagingBuildCache::class.java,
                StagingBuildCacheServiceFactory::class.java
            )
            // Disable Gradle's built-in local cache in staging mode to prevent unobserved hits
            settings.buildCache.local.isEnabled = false
            settings.buildCache.remote(StagingBuildCache::class.java) { cache ->
                cache.isPush = true
                cache.stagingDir = stagingDirValue
                cache.journalDir = journalDirValue
                cache.sessionId = sessionIdValue
                cache.upstreamUrl = upstreamUrlValue
                cache.upstreamAuthHeader = upstreamAuthHeaderValue
                cache.retainUpstreamLocally = retainUpstreamValue
            }
        }
    }
}
