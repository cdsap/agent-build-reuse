package io.github.cdsap.agentbuildreuse.core.identity

import io.github.cdsap.agentbuildreuse.core.digest.Digests
import io.github.cdsap.agentbuildreuse.core.model.SourceState
import io.github.cdsap.agentbuildreuse.core.model.UntrackedPolicy
import java.io.File
import java.nio.file.Files
import java.nio.file.Path
import java.nio.file.StandardCopyOption
import java.util.concurrent.TimeUnit

/**
 * Generates a unique, non-mutating identity for a Git working tree.
 * Uses an isolated temporary GIT_INDEX_FILE so the user's real index, stash,
 * and working tree are never mutated.
 */
interface WorkingTreeIdentity {
    fun computeSourceState(externalInputs: Map<String, String> = emptyMap()): SourceState
}

class WorkingTreeIdentityImpl(
    private val workdir: File,
    private val untrackedPolicy: UntrackedPolicy = UntrackedPolicy.EXCLUDE,
    private val untrackedAllowlist: Set<String> = emptySet()
) : WorkingTreeIdentity {

    override fun computeSourceState(externalInputs: Map<String, String>): SourceState {
        val headCommitSha = runGit(listOf("rev-parse", "HEAD")).trim()
        val gitDirPath = resolveGitDir()
        val stagedChanges = runGit(listOf("diff", "--cached", "--name-only")).trim()
        val unstagedChanges = runGit(listOf("diff", "--name-only")).trim()
        val untrackedFiles = runGit(listOf("ls-files", "--others", "--exclude-standard")).trim()

        val hasStagedChanges = stagedChanges.isNotEmpty()
        val hasUnstagedChanges = unstagedChanges.isNotEmpty()
        val hasUntrackedFiles = untrackedFiles.isNotEmpty()

        val workingTreeSha = computeWorkingTreeSha(gitDirPath)

        val externalInputKeys = externalInputs.keys.sorted()
        val canonicalExternalPairs = externalInputKeys.map { key -> "$key=${externalInputs.getValue(key)}" }
        val externalInputsDigest = Digests.sha256Parts(canonicalExternalPairs)

        return SourceState(
            gitTreeSha = workingTreeSha,
            headCommitSha = headCommitSha,
            externalInputsDigest = externalInputsDigest,
            externalInputKeys = externalInputKeys,
            untrackedPolicy = untrackedPolicy,
            hasStagedChanges = hasStagedChanges,
            hasUnstagedChanges = hasUnstagedChanges,
            hasUntrackedFiles = hasUntrackedFiles
        )
    }

    /**
     * Computes the staged index tree SHA (without mutating anything).
     */
    fun computeStagedTreeSha(): String = runGit(listOf("write-tree")).trim()

    /**
     * Computes the tree SHA for a given commit reference (e.g., HEAD).
     */
    fun computeCommitTreeSha(commitRef: String = "HEAD"): String =
        runGit(listOf("rev-parse", "$commitRef^{tree}")).trim()

    private fun resolveGitDir(): Path {
        val raw = runGit(listOf("rev-parse", "--git-dir")).trim()
        val p = Path.of(raw)
        return if (p.isAbsolute) p else workdir.toPath().resolve(p).normalize()
    }

    private fun computeWorkingTreeSha(gitDir: Path): String {
        val tempIndex = Files.createTempFile("abr-git-index-", ".idx")
        try {
            val env = mapOf("GIT_INDEX_FILE" to tempIndex.toAbsolutePath().toString())
            // Seed temporary index via `read-tree` of the current staged tree so every entry has
            // zeroed stat metadata — making `git add -u` 100% immune to same-second, same-size racy-git edits.
            val stagedTree = runGit(listOf("write-tree")).trim()
            Files.deleteIfExists(tempIndex)
            runGit(listOf("read-tree", stagedTree), env)

            when (untrackedPolicy) {
                UntrackedPolicy.EXCLUDE -> {
                    runGit(listOf("add", "-u"), env)
                }
                UntrackedPolicy.ALLOWLISTED -> {
                    runGit(listOf("add", "-u"), env)
                    untrackedAllowlist.sorted().forEach { rel ->
                        val file = File(workdir, rel)
                        if (file.exists()) {
                            runGit(listOf("add", "--", rel), env)
                        }
                    }
                }
                UntrackedPolicy.INCLUDE_ALL -> {
                    runGit(listOf("add", "-A"), env)
                }
            }
            return runGit(listOf("write-tree"), env).trim()
        } finally {
            Files.deleteIfExists(tempIndex)
        }
    }

    private fun runGit(args: List<String>, extraEnv: Map<String, String> = emptyMap()): String {
        val pb = ProcessBuilder(listOf("git") + args)
            .directory(workdir)
            .redirectErrorStream(true)
        pb.environment().putAll(extraEnv)
        val process = pb.start()
        val output = process.inputStream.bufferedReader().readText()
        val exited = process.waitFor(15, TimeUnit.SECONDS)
        if (!exited) {
            process.destroyForcibly()
            throw RuntimeException("Git command timed out: git ${args.joinToString(" ")}")
        }
        if (process.exitValue() != 0) {
            throw RuntimeException("Git command failed: git ${args.joinToString(" ")}\nOutput: $output")
        }
        return output
    }
}
