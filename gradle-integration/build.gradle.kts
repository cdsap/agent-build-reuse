plugins {
    `java-gradle-plugin`
    alias(libs.plugins.kotlin.jvm)
}

java {
    toolchain {
        languageVersion.set(JavaLanguageVersion.of(17))
    }
}

dependencies {
    implementation(project(":core"))
    testImplementation(project(":project-state"))
    testImplementation(project(":cli"))

    testImplementation(gradleTestKit())
    testImplementation(platform(libs.junit.bom))
    testImplementation(libs.junit.jupiter)
    testRuntimeOnly(libs.junit.platform.launcher)
}

gradlePlugin {
    plugins {
        create("agentBuildReuse") {
            id = "io.github.cdsap.agent-build-reuse"
            implementationClass = "io.github.cdsap.agentbuildreuse.gradle.AgentBuildReuseSettingsPlugin"
            displayName = "Agent Build Reuse"
            description = "Settings plugin for Gradle invocation tracking and native build cache staging."
        }
    }
}

tasks.named<Test>("test") {
    useJUnitPlatform()
}
