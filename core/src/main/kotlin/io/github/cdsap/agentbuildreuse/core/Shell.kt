package io.github.cdsap.agentbuildreuse.core

import java.io.File
import java.util.concurrent.TimeUnit

/**
 * A simple wrapper for executing shell commands within the project.
 * This is used to interact with Git and other system tools.
 */
object Shell {
    /**
     * Executes a command in the specified working directory.
     * 
     * @param command The command and its arguments.
     * @param workingDir The directory in which to run the command.
     * @param timeoutSeconds The maximum time to allow the command to run.
     * @return The result of the command execution.
     * @throws Exception if the command fails or times out.
     */
    fun execute(
        command: List<String>,
        workingDir: File,
        timeoutSeconds: Long = 30
    ): ShellResult {
        val process = ProcessBuilder(command)
            .directory(workingDir)
            .redirectErrorStream(true)
            .start()

        val output = process.inputStream.bufferedReader().readText()
        val exited = process.waitFor(timeoutSeconds, TimeUnit.SECONDS)

        return if (exited && process.exitValue() == 0) {
            ShellResult.Success(output.trim())
        } else if (!exited) {
            process.destroyForcibly()
            ShellResult.Failure("Command timed out after $timeoutSeconds seconds")
        } else {
            ShellResult.Failure(output.trim())
        }
    }

    sealed class ShellResult {
        data class Success(val output: String) : ShellResult()
        data class Failure(val error: String) : ShellResult()
    }
}
