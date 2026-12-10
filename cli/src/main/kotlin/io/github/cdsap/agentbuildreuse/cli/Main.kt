package io.github.cdsap.agentbuildreuse.cli

import io.github.cdsap.agentbuildreuse.core.model.SchemaVersions

object CliMetadata {
    const val VERSION: String = "0.1.0-SNAPSHOT"
    const val PROTOCOL_VERSION: Int = SchemaVersions.V1
}

fun main(args: Array<String>) {
    when (args.firstOrNull()) {
        "version", "--version", "-v" -> println("agent-build-reuse ${CliMetadata.VERSION} (schema v${CliMetadata.PROTOCOL_VERSION})")
        else -> {
            println(
                """
                agent-build-reuse ${CliMetadata.VERSION} (schema v${CliMetadata.PROTOCOL_VERSION})
                Bootstrap CLI skeleton. Subcommands will be delivered across milestones M1-M3:
                  session [start|status|end]
                  run -- ./gradlew ...
                  checkpoint [create|inspect|promote|publish]
                  project-state [capture|inspect|restore]
                  hooks [install|uninstall]
                """.trimIndent()
            )
        }
    }
}
