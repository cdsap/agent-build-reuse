package io.github.cdsap.agentbuildreuse.cli

import io.github.cdsap.agentbuildreuse.core.identity.WorkingTreeIdentityImpl
import io.github.cdsap.agentbuildreuse.core.json.CanonicalJson
import io.github.cdsap.agentbuildreuse.core.model.Checkpoint
import io.github.cdsap.agentbuildreuse.core.model.CommitBinding
import io.github.cdsap.agentbuildreuse.core.model.SchemaVersions
import io.github.cdsap.agentbuildreuse.core.model.TrustPolicy
import io.github.cdsap.agentbuildreuse.core.storage.LocalFileStore
import kotlinx.serialization.Serializable
import java.io.File
import java.nio.charset.StandardCharsets
import java.nio.file.Files
import java.nio.file.Path
import java.nio.file.StandardCopyOption
import java.nio.file.attribute.PosixFilePermission
import java.time.Instant
import java.util.concurrent.TimeUnit

enum class HookPolicy {
    BEST_EFFORT,
    STRICT
}

@Serializable
data class PendingCommitCandidate(
    val schemaVersion: Int = SchemaVersions.V1,
    val repositoryId: String,
    val namespace: String,
    val sessionId: String,
    val stagedTreeSha: String,
    val checkpointId: String,
    val createdAt: String
)

data class PushRefUpdate(
    val localRef: String,
    val localSha: String,
    val remoteRef: String,
    val remoteSha: String
) {
    val isDeletion: Boolean get() = localSha == ZERO_SHA

    companion object {
        const val ZERO_SHA: String = "0000000000000000000000000000000000000000"

        fun parseStdinLines(lines: List<String>): List<PushRefUpdate> =
            lines.mapNotNull { line ->
                val parts = line.trim().split(Regex("\\s+"))
                if (parts.size >= 4) {
                    PushRefUpdate(parts[0], parts[1], parts[2], parts[3])
                } else {
                    null
                }
            }
    }
}

data class HookExecutionResult(
    val exitCode: Int,
    val status: String,
    val boundCommits: List<CommitBinding> = emptyList(),
    val declinedRefs: Map<String, String> = emptyMap()
)

class GitHooksManager(
    private val repoDir: File,
    private val cliCommand: String = "agent-build-reuse"
) {
    fun resolveHooksDir(): Path {
        val configured = runGitOptional(listOf("config", "--get", "core.hooksPath"))?.trim()
        if (!configured.isNullOrBlank()) {
            val p = Path.of(configured)
            return if (p.isAbsolute) p else repoDir.toPath().resolve(p).normalize()
        }
        val gitDirRaw = runGit(listOf("rev-parse", "--git-dir")).trim()
        val gitDir = Path.of(gitDirRaw).let { if (it.isAbsolute) it else repoDir.toPath().resolve(it).normalize() }
        return gitDir.resolve("hooks")
    }

    fun install(hooks: List<String> = MANAGED_HOOKS): List<String> {
        val hooksDir = resolveHooksDir()
        Files.createDirectories(hooksDir)
        val installed = mutableListOf<String>()

        for (hook in hooks) {
            val hookFile = hooksDir.resolve(hook)
            val backupFile = hooksDir.resolve("$hook$USER_BACKUP_SUFFIX")
            if (Files.exists(hookFile)) {
                val existingText = Files.readString(hookFile, StandardCharsets.UTF_8)
                if (!existingText.contains(MANAGED_MARKER) && !Files.exists(backupFile)) {
                    Files.move(hookFile, backupFile, StandardCopyOption.REPLACE_EXISTING)
                }
            }
            val script = renderHookScript(hook, backupFile)
            Files.writeString(hookFile, script, StandardCharsets.UTF_8)
            makeExecutable(hookFile)
            installed += hook
        }
        return installed
    }

    fun uninstall(hooks: List<String> = MANAGED_HOOKS): List<String> {
        val hooksDir = resolveHooksDir()
        val uninstalled = mutableListOf<String>()

        for (hook in hooks) {
            val hookFile = hooksDir.resolve(hook)
            val backupFile = hooksDir.resolve("$hook$USER_BACKUP_SUFFIX")
            if (Files.exists(hookFile)) {
                val content = Files.readString(hookFile, StandardCharsets.UTF_8)
                if (content.contains(MANAGED_MARKER)) {
                    Files.deleteIfExists(hookFile)
                    if (Files.exists(backupFile)) {
                        Files.move(backupFile, hookFile, StandardCopyOption.REPLACE_EXISTING)
                        makeExecutable(hookFile)
                    }
                    uninstalled += hook
                }
            }
        }
        return uninstalled
    }

    private fun renderHookScript(hook: String, backupFile: Path): String = buildString {
        appendLine("#!/usr/bin/env sh")
        appendLine("# $MANAGED_MARKER")
        appendLine("set -e")
        appendLine("if [ \"\${AGENT_BUILD_REUSE_HOOK_ACTIVE:-0}\" = \"1\" ]; then exit 0; fi")
        appendLine("export AGENT_BUILD_REUSE_HOOK_ACTIVE=1")
        appendLine("ORIG_HOOK=\"${backupFile.toAbsolutePath()}\"")
        appendLine("if [ -x \"\$ORIG_HOOK\" ]; then")
        appendLine("  \"\$ORIG_HOOK\" \"\$@\"")
        appendLine("fi")
        appendLine("if command -v $cliCommand >/dev/null 2>&1; then")
        appendLine("  if [ \"\${AGENT_BUILD_REUSE_STRICT_HOOKS:-false}\" = \"true\" ]; then")
        appendLine("    $cliCommand hooks $hook --strict \"\$@\"")
        appendLine("  else")
        appendLine("    $cliCommand hooks $hook \"\$@\" || true")
        appendLine("  fi")
        appendLine("fi")
    }

    private fun makeExecutable(path: Path) {
        try {
            val perms = Files.getPosixFilePermissions(path).toMutableSet()
            perms += PosixFilePermission.OWNER_EXECUTE
            perms += PosixFilePermission.GROUP_EXECUTE
            perms += PosixFilePermission.OTHERS_EXECUTE
            Files.setPosixFilePermissions(path, perms)
        } catch (_: UnsupportedOperationException) {
            path.toFile().setExecutable(true)
        }
    }

    private fun runGitOptional(args: List<String>): String? {
        val p = ProcessBuilder(listOf("git") + args).directory(repoDir).redirectErrorStream(true).start()
        val out = p.inputStream.bufferedReader().readText()
        return if (p.waitFor(10, TimeUnit.SECONDS) && p.exitValue() == 0) out else null
    }

    private fun runGit(args: List<String>): String =
        runGitOptional(args) ?: throw RuntimeException("git ${args.joinToString(" ")} failed")

    companion object {
        const val MANAGED_MARKER = "AGENT_BUILD_REUSE_MANAGED_HOOK_V1"
        const val USER_BACKUP_SUFFIX = ".abr-user-original"
        val MANAGED_HOOKS = listOf("pre-commit", "post-commit", "pre-push")
    }
}

class GitHookHandlers(
    private val repoDir: File,
    private val stateDir: Path = repoDir.toPath().resolve(".agent-build-reuse")
) {
    private val coordinator = CheckpointCoordinator(repoDir, stateDir)
    private val store: LocalFileStore = coordinator.checkpointStore
    private val pendingFile: Path = stateDir.resolve("pending-commit-candidate.json")

    fun handlePreCommit(
        sessionId: String,
        repositoryId: String,
        namespace: String = "default",
        requiredTasks: Set<String> = emptySet(),
        policy: HookPolicy = HookPolicy.BEST_EFFORT
    ): HookExecutionResult {
        val identity = WorkingTreeIdentityImpl(repoDir)
        val stagedTreeSha = identity.computeStagedTreeSha()
        val (targetState, selection) = coordinator.inspectCandidate(
            sessionId = sessionId,
            requiredTasks = requiredTasks,
            useStagedTree = true
        )

        if (!selection.eligible) {
            Files.deleteIfExists(pendingFile)
            val exit = if (policy == HookPolicy.STRICT) 1 else 0
            return HookExecutionResult(
                exitCode = exit,
                status = "DECLINED:${selection.rejectionReason}",
                declinedRefs = mapOf("STAGED" to "${selection.rejectionReason}: ${selection.detail}")
            )
        }

        // Publish local immutable candidate checkpoint for this staged tree
        val cpId = "cp-${stagedTreeSha.take(16)}"
        val existing = store.readCheckpoint(repositoryId, namespace, cpId)
        if (existing == null) {
            val checkpoint = Checkpoint(
                checkpointId = cpId,
                repositoryId = repositoryId,
                namespace = namespace,
                sourceState = targetState,
                selectedInvocationIds = selection.selectedInvocations.map { it.invocation.invocationId },
                requestedTaskCoverage = requiredTasks.sorted(),
                cacheEntries = emptyList(),
                stateArtifacts = emptyList(),
                trustPolicy = TrustPolicy(producerIdentity = "git-pre-commit"),
                createdAt = Instant.now().toString()
            )
            store.publishCheckpoint(checkpoint)
        }

        val pending = PendingCommitCandidate(
            repositoryId = repositoryId,
            namespace = namespace,
            sessionId = sessionId,
            stagedTreeSha = stagedTreeSha,
            checkpointId = cpId,
            createdAt = Instant.now().toString()
        )
        Files.createDirectories(pendingFile.parent)
        Files.writeString(
            pendingFile,
            CanonicalJson.encodeCanonical(PendingCommitCandidate.serializer(), pending),
            StandardCharsets.UTF_8
        )
        return HookExecutionResult(exitCode = 0, status = "CANDIDATE_READY:$cpId")
    }

    fun handlePostCommit(
        policy: HookPolicy = HookPolicy.BEST_EFFORT
    ): HookExecutionResult {
        if (!Files.isRegularFile(pendingFile)) {
            return HookExecutionResult(exitCode = 0, status = "NO_PENDING_CANDIDATE")
        }
        val pending = try {
            CanonicalJson.decodeVersioned(
                PendingCommitCandidate.serializer(),
                Files.readString(pendingFile, StandardCharsets.UTF_8),
                SchemaVersions.V1
            )
        } catch (e: Exception) {
            Files.deleteIfExists(pendingFile)
            return HookExecutionResult(if (policy == HookPolicy.STRICT) 1 else 0, "INVALID_PENDING_CANDIDATE")
        } finally {
            Files.deleteIfExists(pendingFile)
        }

        val headCommit = runGit(listOf("rev-parse", "HEAD")).trim()
        val headTree = runGit(listOf("rev-parse", "HEAD^{tree}")).trim()
        if (headTree != pending.stagedTreeSha) {
            // Safely handles amend / partial / hook-mutated commits without binding stale state!
            val exit = if (policy == HookPolicy.STRICT) 1 else 0
            return HookExecutionResult(
                exitCode = exit,
                status = "TREE_MISMATCH_DECLINED",
                declinedRefs = mapOf(headCommit to "HEAD tree $headTree != candidate staged tree ${pending.stagedTreeSha}")
            )
        }

        val binding = coordinator.bindCommit(
            repositoryId = pending.repositoryId,
            namespace = pending.namespace,
            checkpointId = pending.checkpointId,
            commitRef = headCommit
        )
        return HookExecutionResult(
            exitCode = 0,
            status = "BOUND:${binding.checkpointId}",
            boundCommits = listOf(binding)
        )
    }

    fun handlePrePush(
        repositoryId: String,
        namespace: String = "default",
        refUpdates: List<PushRefUpdate>,
        policy: HookPolicy = HookPolicy.BEST_EFFORT,
        publisher: ((CommitBinding) -> Boolean)? = null
    ): HookExecutionResult {
        val bound = mutableListOf<CommitBinding>()
        val declined = linkedMapOf<String, String>()

        for (update in refUpdates) {
            if (update.isDeletion) {
                continue
            }
            val commitSha = update.localSha
            val commitTree = try {
                runGit(listOf("rev-parse", "$commitSha^{tree}")).trim()
            } catch (e: Exception) {
                declined[update.localRef] = "UNRESOLVABLE_COMMIT:$commitSha"
                continue
            }

            var binding = store.findByCommit(repositoryId, namespace, commitSha)
            if (binding == null) {
                // Check if an immutable checkpoint exists for this exact tree (e.g. --amend / cherry-pick / multiple refs)
                val treeBinding = store.findByTree(repositoryId, namespace, commitTree)
                if (treeBinding != null) {
                    binding = coordinator.bindCommit(repositoryId, namespace, treeBinding.checkpointId, commitSha)
                } else {
                    val cpId = "cp-${commitTree.take(16)}"
                    val cp = store.readCheckpoint(repositoryId, namespace, cpId)
                    if (cp != null && cp.sourceState.gitTreeSha == commitTree) {
                        binding = coordinator.bindCommit(repositoryId, namespace, cpId, commitSha)
                    }
                }
            }

            if (binding == null) {
                declined[update.localRef] = "NO_MATCHING_CHECKPOINT"
                continue
            }

            if (publisher != null) {
                val ok = try {
                    publisher(binding)
                } catch (_: Exception) {
                    false
                }
                if (!ok) {
                    declined[update.localRef] = "PUBLICATION_FAILED"
                    continue
                }
            }
            bound += binding
        }

        val failedInStrict = policy == HookPolicy.STRICT && declined.isNotEmpty()
        return HookExecutionResult(
            exitCode = if (failedInStrict) 1 else 0,
            status = if (declined.isEmpty()) "READY" else "PARTIAL_OR_FALLBACK",
            boundCommits = bound,
            declinedRefs = declined
        )
    }

    private fun runGit(args: List<String>): String {
        val p = ProcessBuilder(listOf("git") + args).directory(repoDir).redirectErrorStream(true).start()
        val out = p.inputStream.bufferedReader().readText()
        if (!p.waitFor(15, TimeUnit.SECONDS) || p.exitValue() != 0) {
            throw RuntimeException("git ${args.joinToString(" ")} failed: $out")
        }
        return out
    }
}
