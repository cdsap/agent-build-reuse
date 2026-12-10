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
