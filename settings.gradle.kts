pluginManagement {
    repositories {
        gradlePluginPortal()
        maven { url = uri("https://maven-central.storage-download.googleapis.com/maven2/") }
        mavenCentral()
    }
}

dependencyResolutionManagement {
    repositoriesMode.set(RepositoriesMode.PREFER_SETTINGS)
    repositories {
        maven { url = uri("https://maven-central.storage-download.googleapis.com/maven2/") }
        mavenCentral()
        gradlePluginPortal()
    }
}

rootProject.name = "agent-build-reuse"

include(
    ":core",
    ":cli",
    ":gradle-integration",
    ":project-state",
    ":test-evidence",
    ":benchmarks"
)
