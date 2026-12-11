package io.github.cdsap.agentbuildreuse.cli

import io.github.cdsap.agentbuildreuse.core.checkpoint.PromotionMode
import io.github.cdsap.agentbuildreuse.core.digest.Digests
import io.github.cdsap.agentbuildreuse.core.identity.WorkingTreeIdentityImpl
import io.github.cdsap.agentbuildreuse.core.journal.FileInvocationJournalStore
import io.github.cdsap.agentbuildreuse.core.model.CompatibilityRequirements
import io.github.cdsap.agentbuildreuse.core.model.SchemaVersions
import io.github.cdsap.agentbuildreuse.core.session.SessionJournal
import io.github.cdsap.agentbuildreuse.core.storage.FileSessionStore
import io.github.cdsap.agentbuildreuse.core.storage.LocalFileStore
import io.github.cdsap.agentbuildreuse.projectstate.ArchiveProjectStateAdapter
import io.github.cdsap.agentbuildreuse.projectstate.CaptureRequest
import io.github.cdsap.agentbuildreuse.projectstate.GradleQuiescenceValidator
import io.github.cdsap.agentbuildreuse.projectstate.ProjectStateProfile
import io.github.cdsap.agentbuildreuse.projectstate.RestoreRequest
import java.io.File
import kotlin.system.exitProcess

object CliMetadata {
    const val VERSION: String = "0.1.0-SNAPSHOT"
    const val PROTOCOL_VERSION: Int = SchemaVersions.V1
}

fun main(args: Array<String>) {
    val exitCode = executeCli(args.toList(), File(System.getProperty("user.dir")))
    if (exitCode != 0) {
        exitProcess(exitCode)
    }
}

fun executeCli(args: List<String>, workingDir: File): Int {
    if (args.isEmpty()) {
        printUsage()
        return 0
    }
    val stateDir = workingDir.resolve(".agent-build-reuse")
    val sessionStore = FileSessionStore(stateDir.resolve("sessions"))
    val sessionJournal = SessionJournal(sessionStore)
    val journalStore = FileInvocationJournalStore(stateDir.resolve("journal").toPath())

    return when (args.first()) {
        "version", "--version", "-v" -> {
            println("agent-build-reuse ${CliMetadata.VERSION} (schema v${CliMetadata.PROTOCOL_VERSION})")
            0
        }
        "session" -> handleSession(args.drop(1), workingDir, sessionJournal, journalStore)
        "run" -> handleRun(args.drop(1), workingDir, sessionJournal, journalStore)
        "checkpoint" -> handleCheckpoint(args.drop(1), workingDir, sessionJournal)
        "project-state" -> handleProjectState(args.drop(1), workingDir)
        "hooks" -> handleHooks(args.drop(1), workingDir, sessionJournal)
        "agent-event" -> handleAgentEvent(args.drop(1), workingDir, sessionJournal)
        "restore" -> handleCiRestore(args.drop(1), workingDir)
        else -> {
            printUsage()
            1
        }
    }
}

private fun handleSession(
    args: List<String>,
    workingDir: File,
    sessionJournal: SessionJournal,
    journalStore: FileInvocationJournalStore
): Int {
    val sub = args.firstOrNull() ?: "status"
    val repoId = workingDir.name.ifBlank { "local-repo" }
    return when (sub) {
        "start" -> {
            val identity = WorkingTreeIdentityImpl(workingDir)
            val sourceState = identity.computeSourceState(emptyMap())
            val worktreeId = Digests.sha256(workingDir.canonicalPath).removePrefix(Digests.SHA256_PREFIX).take(16)
            val session = sessionJournal.startSession(
                repositoryId = repoId,
                worktreeId = worktreeId,
                baseCommitSha = sourceState.headCommitSha ?: "0".repeat(40),
                sourceState = sourceState
            )
            println("Started session ${session.sessionId} (tree=${sourceState.gitTreeSha})")
            0
        }
        "status" -> {
            val latest = sessionJournal.getLatestSession(repoId)
            if (latest == null) {
                println("No active session found.")
                return 0
            }
            val invocations = journalStore.listInvocations(latest.sessionId)
            println("Session: ${latest.sessionId} (active=${latest.finishedAt == null}, invocations=${invocations.size})")
            invocations.forEach { rec ->
                println("  #${rec.invocation.sequence} ${rec.invocation.invocationId} outcome=${rec.invocation.outcome} eligible=${rec.eligibleForCheckpoint} tasks=${rec.tasks.size}")
            }
            0
        }
        "end" -> {
            val sessionId = args.getOrNull(1) ?: sessionJournal.getLatestSession(repoId)?.sessionId
            if (sessionId == null) {
                println("No session to end.")
                return 1
            }
            sessionJournal.endSession(sessionId)
            println("Ended session $sessionId")
            0
        }
        else -> {
            println("Unknown session subcommand: $sub")
            1
        }
    }
}

private fun handleRun(
    args: List<String>,
    workingDir: File,
    sessionJournal: SessionJournal,
    journalStore: FileInvocationJournalStore
): Int {
    val separatorIdx = args.indexOf("--")
    val optionTokens = if (separatorIdx >= 0) args.subList(0, separatorIdx) else emptyList()
    val cmdTokens = if (separatorIdx >= 0) args.subList(separatorIdx + 1, args.size) else args
    if (cmdTokens.isEmpty()) {
        System.err.println("Usage: agent-build-reuse run [--session <id>] -- <command...>")
        return 1
    }
    var explicitSessionId: String? = null
    var i = 0
    while (i < optionTokens.size) {
        if (optionTokens[i] == "--session" && i + 1 < optionTokens.size) {
            explicitSessionId = optionTokens[i + 1]
            i += 2
        } else {
            i++
        }
    }
    val repoId = workingDir.name.ifBlank { "local-repo" }
    val sessionId = explicitSessionId
        ?: sessionJournal.getLatestSession(repoId)?.takeIf { it.finishedAt == null }?.sessionId
        ?: "default"

    val runner = InvocationRunner(workingDir, journalStore)
    val result = runner.run(sessionId = sessionId, command = cmdTokens)
    return result.exitCode
}

private fun handleCheckpoint(
    args: List<String>,
    workingDir: File,
    sessionJournal: SessionJournal
): Int {
    val sub = args.firstOrNull() ?: return 1
    val rest = args.drop(1)
    val repoId = workingDir.name.ifBlank { "local-repo" }
    val coordinator = CheckpointCoordinator(workingDir)

    val sessionId = optionValue(rest, "--session")
        ?: sessionJournal.getLatestSession(repoId)?.takeIf { it.finishedAt == null }?.sessionId
        ?: "default"
    val namespace = optionValue(rest, "--namespace") ?: "default"
    val requiredTasks = optionValues(rest, "--validate")
    val staged = "--staged" in rest

    return when (sub) {
        "inspect", "create" -> {
            val (state, res) = coordinator.inspectCandidate(sessionId, requiredTasks.toSet(), useStagedTree = staged)
            println("Target tree: ${state.gitTreeSha}")
            println("Eligible: ${res.eligible} (${res.detail})")
            if (!res.eligible) {
                println("Rejection: ${res.rejectionReason}")
                return 1
            }
            println("Selected invocations: ${res.selectedInvocations.map { it.invocation.invocationId }}")
            println("Staged entries: ${coordinator.stagingStore.listEntries().size}")
            0
        }
        "promote" -> {
            val targetUrl = optionValue(rest, "--target-cache")
                ?: run {
                    System.err.println("--target-cache <url> is required for checkpoint promote")
                    return 1
                }
            val dryRun = "--dry-run" in rest
            val mode = when (optionValue(rest, "--mode")) {
                "session-all" -> PromotionMode.SESSION_ALL_EXPERIMENTAL
                else -> PromotionMode.FINAL_VALIDATION
            }
            val report = coordinator.promoteWithFinalValidation(
                sessionId = sessionId,
                repositoryId = repoId,
                namespace = namespace,
                requiredTasks = requiredTasks,
                targetScopedCacheUrl = targetUrl,
                mode = mode,
                dryRun = dryRun,
                useStagedTree = staged
            )
            println(
                "Promotion success=${report.success} dryRun=${report.dryRun} mode=${report.mode} " +
                    "validationMs=${report.validationMs} uploadMs=${report.uploadMs} " +
                    "selected=${report.selectedEntriesCount}/${report.totalStagedEntries} " +
                    "bytes=${report.selectedBytes}/${report.totalStagedBytes} " +
                    "checkpoint=${report.checkpoint?.checkpointId}"
            )
            if (report.success) 0 else 1
        }
        "publish" -> {
            val checkpointId = optionValue(rest, "--checkpoint")
                ?: run {
                    System.err.println("--checkpoint <id> is required")
                    return 1
                }
            val commitRef = optionValue(rest, "--commit") ?: "HEAD"
            val binding = coordinator.bindCommit(repoId, namespace, checkpointId, commitRef)
            println("Bound commit ${binding.commitSha} (tree=${binding.treeSha}) -> checkpoint ${binding.checkpointId}")
            0
        }
        else -> {
            System.err.println("Unknown checkpoint subcommand: $sub")
            1
        }
    }
}

private fun handleProjectState(
    args: List<String>,
    workingDir: File
): Int {
    val sub = args.firstOrNull() ?: return 1
    val rest = args.drop(1)
    val repoId = workingDir.name.ifBlank { "local-repo" }
    val namespace = optionValue(rest, "--namespace") ?: "default"
    val storeDir = optionValue(rest, "--store-dir")?.let { File(it).toPath() }
        ?: workingDir.resolve(".agent-build-reuse/store").toPath()
    val store = LocalFileStore(storeDir)
    val adapter = ArchiveProjectStateAdapter(store)
    val compat = currentCompatibility(optionValue(rest, "--gradle-version") ?: "9.7.1")

    return when (sub) {
        "capture" -> {
            val profile = when (optionValue(rest, "--profile")) {
                "incremental-experimental" -> ProjectStateProfile.INCREMENTAL_EXPERIMENTAL
                else -> ProjectStateProfile.OUTPUTS_ONLY
            }
            val paths = optionValues(rest, "--path")
            if (paths.isEmpty()) {
                System.err.println("At least one --path <relative-path> is required")
                return 1
            }
            if ("--quiesce" in rest && profile == ProjectStateProfile.INCREMENTAL_EXPERIMENTAL) {
                val stopped = GradleQuiescenceValidator.quiesceGradleDaemons(workingDir.toPath())
                println("Quiesced Gradle daemons before capture: stopped=$stopped")
            }
            val report = adapter.captureWithReport(
                CaptureRequest(
                    workspaceDir = workingDir.toPath(),
                    profile = profile,
                    compatibility = compat,
                    allowedLogicalPaths = paths,
                    requireQuiescedHistory = "--skip-quiescence-check" !in rest,
                    includeKotlinIncrementalCachesInOutputsOnly = "--include-kotlin-ic" in rest
                )
            )
            println(
                "Captured ${report.artifacts.size} artifact(s) profile=${profile.id} " +
                    "files=${report.totalFiles} uncompressed=${report.totalUncompressedBytes}B " +
                    "compressed=${report.totalCompressedBytes}B durationMs=${report.durationMs}"
            )
            if (report.skippedPaths.isNotEmpty()) {
                println("Skipped paths: ${report.skippedPaths}")
            }
            0
        }
        "inspect" -> {
            val cpId = optionValue(rest, "--checkpoint") ?: return 1
            val cp = store.readCheckpoint(repoId, namespace, cpId) ?: run {
                System.err.println("Checkpoint not found: $cpId")
                return 1
            }
            println("Checkpoint ${cp.checkpointId}: ${cp.stateArtifacts.size} state artifact(s)")
            cp.stateArtifacts.forEach { art ->
                println("  ${art.logicalPath} kind=${art.kind} profile=${art.profile} size=${art.sizeBytes}B digest=${art.blobDigest}")
            }
            0
        }
        "restore" -> {
            val cpId = optionValue(rest, "--checkpoint") ?: return 1
            val allowExperimental = "--allow-experimental-history" in rest
            val cp = store.readCheckpoint(repoId, namespace, cpId) ?: run {
                System.err.println("Checkpoint not found: $cpId")
                return 1
            }
            val report = adapter.restoreWithReport(
                RestoreRequest(
                    workspaceDir = workingDir.toPath(),
                    artifacts = cp.stateArtifacts,
                    currentCompatibility = compat,
                    allowExperimentalHistory = allowExperimental
                )
            )
            println(
                "Restored ${report.outcome.restoredArtifacts.size}/${cp.stateArtifacts.size} artifact(s) " +
                    "files=${report.restoredFiles} bytes=${report.restoredBytes}B durationMs=${report.durationMs}"
            )
            if (report.outcome.declinedReasons.isNotEmpty()) {
                println("Declined: ${report.outcome.declinedReasons}")
            }
            0
        }
        else -> {
            System.err.println("Unknown project-state subcommand: $sub")
            1
        }
    }
}

private fun handleHooks(
    args: List<String>,
    workingDir: File,
    sessionJournal: SessionJournal
): Int {
    val sub = args.firstOrNull() ?: return 1
    val rest = args.drop(1)
    val repoId = workingDir.name.ifBlank { "local-repo" }
    val namespace = optionValue(rest, "--namespace") ?: "default"
    val strict = "--strict" in rest
    val policy = if (strict) HookPolicy.STRICT else HookPolicy.BEST_EFFORT
    val manager = GitHooksManager(workingDir)
    val handlers = GitHookHandlers(workingDir)

    val sessionId = optionValue(rest, "--session")
        ?: sessionJournal.getLatestSession(repoId)?.takeIf { it.finishedAt == null }?.sessionId
        ?: "default"

    return when (sub) {
        "install" -> {
            val installed = manager.install()
            println("Installed Git hooks in ${manager.resolveHooksDir()}: ${installed.joinToString(", ")}")
            0
        }
        "uninstall" -> {
            val removed = manager.uninstall()
            println("Uninstalled Git hooks: ${removed.joinToString(", ")}")
            0
        }
        "pre-commit" -> {
            val required = optionValues(rest, "--validate").toSet()
            val res = handlers.handlePreCommit(sessionId, repoId, namespace, required, policy)
            println("pre-commit: ${res.status}")
            res.exitCode
        }
        "post-commit" -> {
            val res = handlers.handlePostCommit(policy)
            println("post-commit: ${res.status}")
            res.exitCode
        }
        "pre-push" -> {
            val stdinLines = if (System.`in`.available() > 0) {
                System.`in`.bufferedReader().readLines()
            } else {
                emptyList()
            }
            val updates = PushRefUpdate.parseStdinLines(stdinLines)
            val res = handlers.handlePrePush(repoId, namespace, updates, policy)
            println("pre-push: ${res.status} bound=${res.boundCommits.size} declined=${res.declinedRefs}")
            res.exitCode
        }
        else -> {
            System.err.println("Unknown hooks subcommand: $sub")
            1
        }
    }
}

private fun handleAgentEvent(
    args: List<String>,
    workingDir: File,
    sessionJournal: SessionJournal
): Int {
    val runtime = when (optionValue(args, "--adapter")?.lowercase()) {
        "claude-code", "claude" -> AgentRuntime.CLAUDE_CODE
        else -> AgentRuntime.CODEX
    }
    val eventType = when (optionValue(args, "--event")?.uppercase()) {
        "SESSION_START" -> AgentLifecycleEventType.SESSION_START
        "POST_TOOL_USE" -> AgentLifecycleEventType.POST_TOOL_USE
        "SESSION_END" -> AgentLifecycleEventType.SESSION_END
        else -> AgentLifecycleEventType.STOP
    }
    val repoId = workingDir.name.ifBlank { "local-repo" }
    val sessionId = optionValue(args, "--session")
        ?: sessionJournal.getLatestSession(repoId)?.takeIf { it.finishedAt == null }?.sessionId
        ?: "default"

    val record = AgentLifecycleAdapter(workingDir).handleEvent(runtime, eventType, sessionId)
    println("Recorded agent event runtime=${record.runtime} event=${record.eventType} isFinal=${record.isFinal} tree=${record.treeSha}")
    return 0
}

private fun handleCiRestore(
    args: List<String>,
    workingDir: File
): Int {
    val repoId = optionValue(args, "--repo") ?: workingDir.name.ifBlank { "local-repo" }
    val namespace = optionValue(args, "--namespace") ?: "default"
    val commitRef = optionValue(args, "--commit") ?: "HEAD"
    val remoteUrl = optionValue(args, "--remote")
    val token = optionValue(args, "--token") ?: System.getenv("AGENT_BUILD_REUSE_CI_TOKEN") ?: ""
    val signingSecret = optionValue(args, "--signing-secret") ?: System.getenv("AGENT_BUILD_REUSE_SIGNING_SECRET")
    val allowExperimental = "--allow-experimental-history" in args
    val profile = when (optionValue(args, "--profile")) {
        "incremental-experimental" -> ProjectStateProfile.INCREMENTAL_EXPERIMENTAL
        else -> ProjectStateProfile.OUTPUTS_ONLY
    }
    val gradleVer = optionValue(args, "--gradle-version") ?: "9.7.1"
    val compat = currentCompatibility(gradleVer)
    val expectedSavingsMs = optionValue(args, "--expected-savings-ms")?.toLongOrNull()
    val minNetGainMs = optionValue(args, "--min-net-gain-ms")?.toLongOrNull() ?: 500L
    val costPolicy = expectedSavingsMs?.let {
        RestoreCostPolicy(measuredCriticalPathAvoidedMs = it, minNetGainMs = minNetGainMs)
    }

    val coordinator = if (!remoteUrl.isNullOrBlank()) {
        CiRestoreCoordinator.forRemote(workingDir, remoteUrl, repoId, namespace, token, signingSecret)
    } else {
        val localStore = LocalFileStore(workingDir.resolve(".agent-build-reuse/store").toPath())
        CiRestoreCoordinator(workingDir, localStore, localStore, localStore)
    }

    val result = coordinator.restoreForCheckedOutCommit(
        repositoryId = repoId,
        namespace = namespace,
        commitRef = commitRef,
        profile = profile,
        compatibility = compat,
        allowExperimentalHistory = allowExperimental,
        costPolicy = costPolicy
    )
    println(
        "CI restore: restored=${result.restored} checkpoint=${result.checkpointId} " +
            "artifacts=${result.restoredArtifactsCount} reason=${result.reason} " +
            "fallback=${result.fallbackToNormalBuild}"
    )
    // Fail-open in CI: missing/unavailable remote checkpoint falls back cleanly to normal Gradle build
    return 0
}

private fun currentCompatibility(gradleVersion: String): CompatibilityRequirements = CompatibilityRequirements(
    gradleVersion = gradleVersion,
    javaMajorVersion = System.getProperty("java.version", "17").substringBefore('.'),
    javaVendor = System.getProperty("java.vendor", "unknown"),
    osFamily = System.getProperty("os.name", "unknown").substringBefore(' ').lowercase(),
    osArch = System.getProperty("os.arch", "unknown")
)

private fun optionValue(args: List<String>, flag: String): String? {
    val idx = args.indexOf(flag)
    return if (idx >= 0 && idx + 1 < args.size) args[idx + 1] else null
}

private fun optionValues(args: List<String>, flag: String): List<String> {
    val values = mutableListOf<String>()
    var i = 0
    while (i < args.size) {
        if (args[i] == flag && i + 1 < args.size) {
            values += args[i + 1]
            i += 2
        } else {
            i++
        }
    }
    return values
}

private fun printUsage() {
    println(
        """
        agent-build-reuse ${CliMetadata.VERSION} (schema v${CliMetadata.PROTOCOL_VERSION})
        Usage:
          agent-build-reuse session [start|status|end]
          agent-build-reuse run [--session <id>] -- ./gradlew ...
          agent-build-reuse checkpoint [create|inspect|promote|publish] [options]
          agent-build-reuse project-state [capture|inspect|restore] [options]
          agent-build-reuse hooks [install|uninstall|pre-commit|post-commit|pre-push] [options]
          agent-build-reuse agent-event --adapter [codex|claude-code] --event [STOP|...]
          agent-build-reuse restore --commit <sha> [--remote <url>] [--profile outputs-only]
          agent-build-reuse version
        """.trimIndent()
    )
}
