pluginManagement {
    repositories {
        gradlePluginPortal()
        mavenCentral()
    }
}

dependencyResolutionManagement {
    repositoriesMode.set(RepositoriesMode.PREFER_SETTINGS)
    repositories {
        mavenCentral()
    }
}

val remoteCacheUrl = providers.gradleProperty("abr02.remoteCacheUrl").orNull
val remoteCachePush = providers.gradleProperty("abr02.remoteCachePush").orNull?.toBoolean() ?: false
val enableLocalCache = providers.gradleProperty("abr02.localCache").orNull?.toBoolean() ?: false

buildCache {
    local {
        isEnabled = enableLocalCache
    }
    if (!remoteCacheUrl.isNullOrBlank()) {
        remote<HttpBuildCache> {
            url = uri(remoteCacheUrl)
            isPush = remoteCachePush
            isAllowInsecureProtocol = true
        }
    }
}

rootProject.name = "jvm-multi-module-fixture"

include(":core-java", ":feature-kotlin", ":app")
