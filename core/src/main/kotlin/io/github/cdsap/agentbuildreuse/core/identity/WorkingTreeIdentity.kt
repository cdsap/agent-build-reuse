package io.github.cdsap.agentbuildreuse.core.identity

import io.github.cdsap.agentbuildreuse.core.digest.Digests
import io.github.cdsap.agentbuildreuse.core.model.SourceState
import io.github.cdsap.agentbuildreuse.core.model.UntrackedPolicy
import java.io.File
import java.util.concurrent.TimeUnit

/**
 * A service that generates a unique, non-mutating identity for a Git working tree.
 * The identity captures the current HEAD, the staged files (via write-tree),
 * and the content of unstaged and untracked files.
 */
interface WorkingTreeIdentity {
    /**
     * Computices the current [SourceState] based on the working tree contents and provided external inputs.
     *
     * @param externalInputs A map of input keys to their values (e.g. environment variables, toolchain versions).
     * @return The computed [SourceState].
     */
    fun computeSourceState(externalInputs: Map<String, String>): SourceState
}

class WorkingTreeIdentityImpl(
    private val workdir: File
) : WorkingTreeIdentity {

    override fun computeSourceState(externalInputs: Map<String, String>): SourceState {
        val headCommitSha = runGit("rev-parse", "HEAD").trim()
        val gitTreeSha = runGit("write-tree").trim()

        val stagedChanges = runGit("diff", "--cached", "--name-only").trim()
        val unstagedChanges = runGit("diff", "--name-only").trim()
        val untrackedFiles = runGit("ls-files", "--others", "--exclude-standard").trim()

        val hasStagedChanges = stagedChanges.isNotEmpty()
        val hasUnstagedChanges = unstagedChanges.isNotEmpty()
        val hasUntrackedFiles = untrackedFiles.isNotEmpty()

        // To make the identity sensitive to content of unstaged and untracked files
        // we collect their object SHAs using `git hash-object -f`
        val unstagedHashes = if (hasUnstagedChanges) {
            untrackedFiles.lineSequence()
                .map { runGit("hash-object", "-f", it).trim() }
                .sorted()
                .toList()
        } else {
            emptyList<String>()
        }

        val untrackedHashes = if (hasUntrackedFiles) {
            untrackedFiles.lineSequence()
                .map { runGit("hash-object", "-f", it).trim() }
                .sorted()
                .toList()
        } else {
            emptyList<String>()
        }

        val externalInputKeys = externalInputs.keys.sorted()
        val externalInputValues = externalInputs.values.sorted()

        // Incorporate all state information into a single digest.
        val externalInputsDigest = Digests.sha256Parts(
            listOf(
                headCommitSha,
                gitTreeSha,
                unstagedHashes.joinToString(","),
                untrackedHashes.joinToString(","),
                externalInputKeys.joinToString(","),
                externalInputValues.joinToString(",")
            )
        )

        return SourceState(
            gitTreeSha = gitTreeSha,
            headCommitSha = headCommitSha,
            externalInputsDigest = externalInputsDigest,
            externalInputKeys = externalInputKeys,
            untrackedPolicy = UntrackedPolicy.EXCLUDE,
            hasStagedChanges = hasStagedChanges,
            hasUnstagedChanges = hasUnstagedChanges,
            hasUntrackedFiles = hasUntrackedFiles
        )
    }

    private fun runGit(vararg args: String): String {
        val process = ProcessBuilder("git", *args)
            .directory(workdir)
            .redirectErrorStream(true)
            .start()

        val output = process.inputStream.bufferedReader().readText()
        val exited = process.waitFor(10, TimeUnit.SECONDS)

        if (!exited || process.exitValue() != 0) {
            throw RuntimeException("Git command failed: git ${args.joinToString(" ")}\nOutput: $output")
        }
        return output
    }
}
