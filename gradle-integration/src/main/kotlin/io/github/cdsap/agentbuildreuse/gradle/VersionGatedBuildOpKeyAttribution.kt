package io.github.cdsap.agentbuildreuse.gradle

import io.github.cdsap.agentbuildreuse.core.checkpoint.FileTaskKeyObservationStore
import io.github.cdsap.agentbuildreuse.core.checkpoint.TaskKeyObservation
import io.github.cdsap.agentbuildreuse.core.model.CacheOrigin
import org.gradle.api.initialization.Settings
import java.lang.reflect.Proxy
import java.nio.file.Path
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.atomic.AtomicLong

/**
 * Version-gated Gradle Build Operation listener (ABR-11 / ABR-17) that records verified
 * `(taskPath -> nativeBuildCacheKey)` observations during agent sessions.
 *
 * Safety invariants:
 * - Strictly gated to [SUPPORTED_GRADLE_VERSIONS] (currently `9.7.1`) and opt-in property
 *   `agentBuildReuse.keyAttribution.enabled=true`.
 * - Invokes methods via Gradle's public `BuildOperationType` interfaces via reflection so any
 *   contract change or unsupported Gradle version degrades cleanly to a no-op (causing
 *   `VersionGatedKeyAttributionSelector` to fall back to ABR-06's fresh-workspace validation).
 */
object VersionGatedBuildOpKeyAttribution {

    val SUPPORTED_GRADLE_VERSIONS: Set<String> = setOf("9.7.1")
    private val sequenceCounter = AtomicLong(0L)

    fun isSupportedGradleVersion(gradleVersion: String): Boolean =
        gradleVersion in SUPPORTED_GRADLE_VERSIONS

    fun tryRegister(
        settings: Settings,
        journalDir: Path,
        sessionId: String
    ): Boolean {
        val gradleVersion = settings.gradle.gradleVersion
        if (!isSupportedGradleVersion(gradleVersion)) {
            return false
        }
        return try {
            val cl = settings.gradle.javaClass.classLoader
            val gradleInternalClass = Class.forName("org.gradle.api.internal.GradleInternal", false, cl)
            val listenerManagerClass = Class.forName("org.gradle.internal.operations.BuildOperationListenerManager", false, cl)
            val listenerInterface = Class.forName("org.gradle.internal.operations.BuildOperationListener", false, cl)
            val descriptorClass = Class.forName("org.gradle.internal.operations.BuildOperationDescriptor", false, cl)
            val finishEventClass = Class.forName("org.gradle.internal.operations.OperationFinishEvent", false, cl)

            val executeTaskDetailsIf = Class.forName("org.gradle.api.internal.tasks.execution.ExecuteTaskBuildOperationType\$Details", false, cl)
            val executeTaskResultIf = Class.forName("org.gradle.api.internal.tasks.execution.ExecuteTaskBuildOperationType\$Result", false, cl)
            val snapshotInputsResultIf = Class.forName("org.gradle.api.internal.tasks.SnapshotTaskInputsBuildOperationType\$Result", false, cl)
            val remoteStoreDetailsIf = Class.forName("org.gradle.caching.internal.operations.BuildCacheRemoteStoreBuildOperationType\$Details", false, cl)
            val remoteLoadDetailsIf = Class.forName("org.gradle.caching.internal.operations.BuildCacheRemoteLoadBuildOperationType\$Details", false, cl)

            val getIdMethod = descriptorClass.getMethod("getId")
            val getParentIdMethod = descriptorClass.getMethod("getParentId")
            val getDetailsMethod = descriptorClass.getMethod("getDetails")
            val getResultMethod = finishEventClass.getMethod("getResult")

            val getTaskPathMethod = executeTaskDetailsIf.getMethod("getTaskPath")
            val getSkipMessageMethod = executeTaskResultIf.getMethod("getSkipMessage")
            val getHashBytesMethod = snapshotInputsResultIf.getMethod("getHashBytes")
            val getRemoteStoreKeyMethod = remoteStoreDetailsIf.getMethod("getCacheKey")
            val getRemoteLoadKeyMethod = remoteLoadDetailsIf.getMethod("getCacheKey")

            if (!gradleInternalClass.isInstance(settings.gradle)) return false
            val services = gradleInternalClass.getMethod("getServices").invoke(settings.gradle)
            val manager = services.javaClass.getMethod("get", Class::class.java).invoke(services, listenerManagerClass)

            val observationStore = FileTaskKeyObservationStore(journalDir)
            val addListener = listenerManagerClass.getMethod("addListener", listenerInterface)
            val removeListener = listenerManagerClass.getMethod("removeListener", listenerInterface)

            val parentByOpId = ConcurrentHashMap<Any, Any>()
            val taskPathByOpId = ConcurrentHashMap<Any, String>()
            val observedKeyByTaskOpId = ConcurrentHashMap<Any, String>()

            val proxy = Proxy.newProxyInstance(
                listenerInterface.classLoader,
                arrayOf(listenerInterface)
            ) { self, method, args ->
                when (method.name) {
                    "equals" -> self === args?.firstOrNull()
                    "hashCode" -> System.identityHashCode(self)
                    "toString" -> "AgentBuildReuseKeyAttributionListener($sessionId)"
                    "started" -> {
                        val descriptor = args?.firstOrNull()
                        if (descriptor != null) {
                            runCatching {
                                val id = getIdMethod.invoke(descriptor)
                                val parentId = getParentIdMethod.invoke(descriptor)
                                if (id != null && parentId != null) {
                                    parentByOpId[id] = parentId
                                }
                                val details = getDetailsMethod.invoke(descriptor)
                                if (id != null && executeTaskDetailsIf.isInstance(details)) {
                                    val taskPath = getTaskPathMethod.invoke(details) as? String
                                    if (!taskPath.isNullOrBlank()) {
                                        taskPathByOpId[id] = taskPath
                                    }
                                }
                            }
                        }
                        null
                    }
                    "finished" -> {
                        val descriptor = args?.getOrNull(0)
                        val finishEvent = args?.getOrNull(1)
                        if (descriptor != null && finishEvent != null) {
                            runCatching {
                                val id = getIdMethod.invoke(descriptor) ?: return@runCatching
                                val details = getDetailsMethod.invoke(descriptor)
                                val result = getResultMethod.invoke(finishEvent)

                                // Capture cache key from SnapshotTaskInputs or BuildCache remote operations
                                val capturedKey: String? = when {
                                    snapshotInputsResultIf.isInstance(result) -> {
                                        val bytes = getHashBytesMethod.invoke(result) as? ByteArray
                                        bytes?.takeIf { it.isNotEmpty() }?.joinToString("") { "%02x".format(it) }
                                    }
                                    remoteStoreDetailsIf.isInstance(details) ->
                                        getRemoteStoreKeyMethod.invoke(details) as? String
                                    remoteLoadDetailsIf.isInstance(details) ->
                                        getRemoteLoadKeyMethod.invoke(details) as? String
                                    else -> null
                                }
                                if (!capturedKey.isNullOrBlank()) {
                                    val taskOpId = findEnclosingTaskOpId(id, parentByOpId, taskPathByOpId)
                                    if (taskOpId != null) {
                                        observedKeyByTaskOpId[taskOpId] = capturedKey
                                    }
                                }

                                // Emit verified observation when ExecuteTaskBuildOperation completes
                                if (executeTaskDetailsIf.isInstance(details)) {
                                    val taskPath = taskPathByOpId.remove(id)
                                        ?: (getTaskPathMethod.invoke(details) as? String)
                                    val key = observedKeyByTaskOpId.remove(id)
                                    if (!taskPath.isNullOrBlank() && !key.isNullOrBlank()) {
                                        val skipMsg = if (executeTaskResultIf.isInstance(result)) {
                                            getSkipMessageMethod.invoke(result) as? String
                                        } else {
                                            null
                                        }
                                        val origin = when (skipMsg) {
                                            "FROM-CACHE" -> CacheOrigin.STAGING_LOCAL
                                            else -> CacheOrigin.LOCAL_AGENT
                                        }
                                        observationStore.appendObservation(
                                            sessionId = sessionId,
                                            observation = TaskKeyObservation(
                                                taskPath = taskPath,
                                                nativeKey = key,
                                                origin = origin,
                                                invocationSequence = sequenceCounter.incrementAndGet(),
                                                sourceTreeSha = "observed-at-execution",
                                                provenance = "gradle-build-op:$gradleVersion"
                                            )
                                        )
                                    }
                                }
                                parentByOpId.remove(id)
                            }
                        }
                        null
                    }
                    else -> null
                }
            }

            addListener.invoke(manager, proxy)
            @Suppress("DEPRECATION")
            settings.gradle.buildFinished {
                runCatching { removeListener.invoke(manager, proxy) }
                parentByOpId.clear()
                taskPathByOpId.clear()
                observedKeyByTaskOpId.clear()
            }
            true
        } catch (_: Throwable) {
            false
        }
    }

    private fun findEnclosingTaskOpId(
        startId: Any,
        parentByOpId: ConcurrentHashMap<Any, Any>,
        taskPathByOpId: ConcurrentHashMap<Any, String>
    ): Any? {
        var cur: Any? = startId
        var depth = 0
        while (cur != null && depth < 32) {
            if (taskPathByOpId.containsKey(cur)) return cur
            cur = parentByOpId[cur]
            depth++
        }
        return null
    }
}
