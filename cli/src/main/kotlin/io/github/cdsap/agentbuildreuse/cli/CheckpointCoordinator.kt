package io.github.cdsap.agentbuildreuse.cli

import io.github.cdsap.agentbuildreuse.core.cache.StagingCacheStore
import io.github.cdsap.agentbuildreuse.core.checkpoint.CandidateSelectionResult
import io.github.cdsap.agentbuildreuse.core.checkpoint.CheckpointSelector
import io.github.cdsap.agentbuildreuse.core.checkpoint.FileTaskKeyObservationStore
import io.github.cdsap.agentbuildreuse.core.checkpoint.HttpCachePromoter
import io.github.cdsap.agentbuildreuse.core.checkpoint.OptimizedSelectionStatus
import io.github.cdsap.agentbuildreuse.core.checkpoint.PromotionMode
import io.github.cdsap.agentbuildreuse.core.checkpoint.PromotionReport
import io.github.cdsap.agentbuildreuse.core.checkpoint.VersionGatedKeyAttributionSelector
import io.github.cdsap.agentbuildreuse.core.identity.WorkingTreeIdentityImpl
import io.github.cdsap.agentbuildreuse.core.journal.ActiveInvocationPointer
import io.github.cdsap.agentbuildreuse.core.journal.FileInvocationJournalStore
import io.github.cdsap.agentbuildreuse.core.model.CommitBinding
import io.github.cdsap.agentbuildreuse.core.model.SourceState
import io.github.cdsap.agentbuildreuse.core.storage.LocalFileStore
import java.io.File
import java.nio.file.Files
import java.nio.file.Path
import java.time.Instant
import java.util.UUID
import java.util.concurrent.TimeUnit

/**
 * Coordinates candidate selection, fresh-workspace final validation, cache promotion, and commit binding.
 */
class CheckpointCoordinator(
    private val repoDir: File,
    private val stateDir: Path = repoDir.toPath().resolve(".agent-build-reuse")
) {
    val journalStore: FileInvocationJournalStore = FileInvocationJournalStore(stateDir.resolve("journal"))
    val keyObservationStore: FileTaskKeyObservationStore = FileTaskKeyObservationStore(stateDir.resolve("journal"))
    val stagingStore: StagingCacheStore = StagingCacheStore(stateDir.resolve("staging-cache"))
    val checkpointStore: LocalFileStore = LocalFileStore(stateDir.resolve("store"))
    private val selector = CheckpointSelector()
    private val keyAttributionSelector = VersionGatedKeyAttributionSelector()

    fun inspectCandidate(
        sessionId: String,
        requiredTasks: Set<String>,
        externalInputs: Map<String, String> = emptyMap(),
        useStagedTree: Boolean = false
    ): Pair<SourceState, CandidateSelectionResult> {
        val identity = WorkingTreeIdentityImpl(repoDir)
        val workingState = identity.computeSourceState(externalInputs)
        val targetState = if (useStagedTree) {
            workingState.copy(gitTreeSha = identity.computeStagedTreeSha())
        } else {
            workingState
        }
        val invocations = journalStore.listInvocations(sessionId)
        return targetState to selector.selectCandidate(invocations, targetState, requiredTasks)
    }

    /**
     * Runs a correctness-first promotion: exports [targetTreeSha] into a fresh workspace with empty
     * outputs/history, executes [validationGradleCommand] against the local staging cache, selects
     * only local agent-produced entries observed during that validation, and uploads them to
     * [targetScopedCacheUrl].
     */
    fun promoteWithFinalValidation(
        sessionId: String,
        repositoryId: String,
        namespace: String,
        requiredTasks: List<String>,
        targetScopedCacheUrl: String,
        producerIdentity: String = "trusted-agent",
        mode: PromotionMode = PromotionMode.FINAL_VALIDATION,
        dryRun: Boolean = false,
        externalInputs: Map<String, String> = emptyMap(),
        useStagedTree: Boolean = false,
        upstreamReadCacheUrl: String? = null,
        authHeader: String? = null,
        validationRunner: ((freshWorkspace: Path, validationSessionId: String, validationInvocationId: String) -> Int)? = null
    ): PromotionReport {
        val (targetState, selection) = inspectCandidate(sessionId, requiredTasks.toSet(), externalInputs, useStagedTree)
        if (!selection.eligible) {
            throw IllegalStateException("No eligible checkpoint candidate: ${selection.rejectionReason} — ${selection.detail}")
        }
        val treeSha = requireNotNull(targetState.gitTreeSha) { "Target SourceState has no gitTreeSha" }

        val promoter = HttpCachePromoter(stagingStore, checkpointStore)

        var validationMs = 0L
        val validationEvents = if (mode == PromotionMode.FINAL_VALIDATION) {
            val validationSessionId = "$sessionId-val"
            val validationInvocationId = "val-${UUID.randomUUID()}"
            val freshWs = Files.createTempDirectory("abr-final-validation-")
            try {
                exportGitTree(treeSha, freshWs)
                journalStore.writeActiveInvocation(
                    ActiveInvocationPointer(
                        sessionId = validationSessionId,
                        invocationId = validationInvocationId,
                        createdAt = Instant.now().toString()
                    )
                )
                val t0 = System.nanoTime()
                val exitCode = if (validationRunner != null) {
                    validationRunner(freshWs, validationSessionId, validationInvocationId)
                } else {
                    runDefaultGradleValidation(
                        freshWorkspace = freshWs,
                        requiredTasks = requiredTasks,
                        validationSessionId = validationSessionId,
                        upstreamReadCacheUrl = upstreamReadCacheUrl
                    )
                }
                validationMs = (System.nanoTime() - t0) / 1_000_000L
                if (exitCode != 0) {
                    throw IllegalStateException("Final validation build failed with exit code $exitCode")
                }
                journalStore.readCacheEvents(validationSessionId, validationInvocationId)
            } finally {
                journalStore.clearActiveInvocation(validationSessionId)
                freshWs.toFile().deleteRecursively()
            }
        } else {
            emptyList()
        }

        val plan = promoter.planPromotion(mode, validationEvents)
        return promoter.promote(
            plan = plan,
            targetScopedCacheUrl = targetScopedCacheUrl,
            repositoryId = repositoryId,
            namespace = namespace,
            sourceState = targetState,
            selectedInvocationIds = selection.selectedInvocations.map { it.invocation.invocationId },
            requiredTasks = requiredTasks,
            producerIdentity = producerIdentity,
            validationMs = validationMs,
            dryRun = dryRun,
            authHeader = authHeader
        )
    }

    /**
     * Opt-in ABR-11 / ABR-17 optimization: attempts to promote verified attributed local keys using
     * [VersionGatedKeyAttributionSelector] (skipping the fresh-workspace validation build when every
     * required task has a verified key observation on a supported Gradle version).
     *
     * Automatically falls back to [promoteWithFinalValidation] whenever Gradle version is unsupported
     * or attribution coverage is incomplete.
     */
    fun promoteWithAttributedKeysOrFallback(
        sessionId: String,
        repositoryId: String,
        namespace: String,
        gradleVersion: String,
        requiredTasks: List<String>,
        targetScopedCacheUrl: String,
        producerIdentity: String = "trusted-agent",
        dryRun: Boolean = false,
        externalInputs: Map<String, String> = emptyMap(),
        useStagedTree: Boolean = false,
        hasIncludedBuildsOrTransformsWithoutTelemetry: Boolean = false,
        upstreamReadCacheUrl: String? = null,
        authHeader: String? = null,
        validationRunner: ((freshWorkspace: Path, validationSessionId: String, validationInvocationId: String) -> Int)? = null
    ): PromotionReport {
        val (targetState, selection) = inspectCandidate(sessionId, requiredTasks.toSet(), externalInputs, useStagedTree)
        if (!selection.eligible) {
            throw IllegalStateException("No eligible checkpoint candidate: ${selection.rejectionReason} — ${selection.detail}")
        }

        val observations = keyObservationStore.readObservations(sessionId)
        val decision = keyAttributionSelector.selectKeysOrFallback(
            gradleVersion = gradleVersion,
            requiredTasks = requiredTasks.toSet(),
            observations = observations,
            hasIncludedBuildsOrTransformsWithoutTelemetry = hasIncludedBuildsOrTransformsWithoutTelemetry
        )
        if (decision.status != OptimizedSelectionStatus.COMPLETE_KEY_COVERAGE) {
            return promoteWithFinalValidation(
                sessionId = sessionId,
                repositoryId = repositoryId,
                namespace = namespace,
                requiredTasks = requiredTasks,
                targetScopedCacheUrl = targetScopedCacheUrl,
                producerIdentity = producerIdentity,
                mode = PromotionMode.FINAL_VALIDATION,
                dryRun = dryRun,
                externalInputs = externalInputs,
                useStagedTree = useStagedTree,
                upstreamReadCacheUrl = upstreamReadCacheUrl,
                authHeader = authHeader,
                validationRunner = validationRunner
            )
        }

        val promoter = HttpCachePromoter(stagingStore, checkpointStore)
        val plan = promoter.planPromotionForAttributedKeys(decision.selectedKeys)
        return promoter.promote(
            plan = plan,
            targetScopedCacheUrl = targetScopedCacheUrl,
            repositoryId = repositoryId,
            namespace = namespace,
            sourceState = targetState,
            selectedInvocationIds = selection.selectedInvocations.map { it.invocation.invocationId },
            requiredTasks = requiredTasks,
            producerIdentity = producerIdentity,
            validationMs = 0L,
            dryRun = dryRun,
            authHeader = authHeader
        )
    }

    /**
     * Binds an immutable checkpoint to an existing Git commit after verifying that the commit's tree
     * matches the checkpoint's validated source tree.
     */
    fun bindCommit(
        repositoryId: String,
        namespace: String,
        checkpointId: String,
        commitRef: String = "HEAD"
    ): CommitBinding {
        val checkpoint = checkpointStore.readCheckpoint(repositoryId, namespace, checkpointId)
            ?: throw IllegalArgumentException("Checkpoint not found: $checkpointId")
        val digest = checkpointStore.checkpointDigest(repositoryId, namespace, checkpointId)!!

        val commitSha = runGit(listOf("rev-parse", commitRef)).trim()
        val commitTreeSha = runGit(listOf("rev-parse", "$commitRef^{tree}")).trim()
        if (checkpoint.sourceState.gitTreeSha != commitTreeSha) {
            throw IllegalStateException(
                "Commit $commitSha tree ($commitTreeSha) does not match checkpoint $checkpointId tree (${checkpoint.sourceState.gitTreeSha})"
            )
        }

        val binding = CommitBinding(
            repositoryId = repositoryId,
            namespace = namespace,
            commitSha = commitSha,
            treeSha = commitTreeSha,
            checkpointId = checkpointId,
            checkpointDigest = digest,
            revision = 1,
            publishedAt = Instant.now().toString()
        )
        return checkpointStore.bindCommit(binding)
    }

    private fun exportGitTree(treeSha: String, destination: Path) {
        val archiveTar = Files.createTempFile("abr-tree-", ".tar")
        try {
            val archiveProc = ProcessBuilder("git", "archive", "--format=tar", "-o", archiveTar.toString(), treeSha)
                .directory(repoDir)
                .redirectErrorStream(true)
                .start()
            val out = archiveProc.inputStream.bufferedReader().readText()
            if (!archiveProc.waitFor(30, TimeUnit.SECONDS) || archiveProc.exitValue() != 0) {
                throw RuntimeException("git archive failed for tree $treeSha: $out")
            }
            val extractProc = ProcessBuilder("tar", "-xf", archiveTar.toString(), "-C", destination.toString())
                .redirectErrorStream(true)
                .start()
            val tarOut = extractProc.inputStream.bufferedReader().readText()
            if (!extractProc.waitFor(30, TimeUnit.SECONDS) || extractProc.exitValue() != 0) {
                throw RuntimeException("tar extract failed: $tarOut")
            }
        } finally {
            Files.deleteIfExists(archiveTar)
        }
    }

    private fun runDefaultGradleValidation(
        freshWorkspace: Path,
        requiredTasks: List<String>,
        validationSessionId: String,
        upstreamReadCacheUrl: String?
    ): Int {
        val gradlew = freshWorkspace.resolve("gradlew").toFile()
        val executable = if (gradlew.exists()) gradlew.absolutePath else "gradle"
        val cmd = mutableListOf(
            executable,
            *requiredTasks.toTypedArray(),
            "--build-cache",
            "--no-daemon",
            "-PagentBuildReuse.stagingCache.enabled=true",
            "-PagentBuildReuse.stagingCache.dir=${stagingStore.rootDir.toAbsolutePath()}",
            "-PagentBuildReuse.journalDir=${stateDir.resolve("journal").toAbsolutePath()}",
            "-PagentBuildReuse.sessionId=$validationSessionId"
        )
        if (!upstreamReadCacheUrl.isNullOrBlank()) {
            cmd += "-PagentBuildReuse.stagingCache.upstreamUrl=$upstreamReadCacheUrl"
        }
        val proc = ProcessBuilder(cmd)
            .directory(freshWorkspace.toFile())
            .redirectErrorStream(true)
            .start()
        proc.inputStream.bufferedReader().readText()
        return proc.waitFor()
    }

    private fun runGit(args: List<String>): String {
        val proc = ProcessBuilder(listOf("git") + args)
            .directory(repoDir)
            .redirectErrorStream(true)
            .start()
        val out = proc.inputStream.bufferedReader().readText()
        if (!proc.waitFor(15, TimeUnit.SECONDS) || proc.exitValue() != 0) {
            throw RuntimeException("git ${args.joinToString(" ")} failed: $out")
        }
        return out
    }
}
