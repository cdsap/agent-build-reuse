import java.io.File
import java.lang.reflect.Proxy
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicLong

// Gradle 9.7.1 BuildOperation profiler (read-only observer via BuildOperationListenerManager).
// Configure output path via -Dabr.profile.out=/tmp/profile-ops.json
val outPath = System.getProperty("abr.profile.out") ?: ""

if (outPath.isNotBlank()) {
    try {
        val cl = gradle.javaClass.classLoader
        val gradleInternalClass = Class.forName("org.gradle.api.internal.GradleInternal", false, cl)
        val listenerManagerClass = Class.forName("org.gradle.internal.operations.BuildOperationListenerManager", false, cl)
        val listenerInterface = Class.forName("org.gradle.internal.operations.BuildOperationListener", false, cl)
        val descriptorClass = Class.forName("org.gradle.internal.operations.BuildOperationDescriptor", false, cl)
        val finishEventClass = Class.forName("org.gradle.internal.operations.OperationFinishEvent", false, cl)

        val getDetails = descriptorClass.getMethod("getDetails")
        val getDisplayName = descriptorClass.getMethod("getDisplayName")
        val getStartTime = finishEventClass.getMethod("getStartTime")
        val getEndTime = finishEventClass.getMethod("getEndTime")
        val getResult = finishEventClass.getMethod("getResult")

        val executeTaskDetailsIf = runCatching {
            Class.forName("org.gradle.api.internal.tasks.execution.ExecuteTaskBuildOperationType\$Details", false, cl)
        }.getOrNull()
        val executeTaskResultIf = runCatching {
            Class.forName("org.gradle.api.internal.tasks.execution.ExecuteTaskBuildOperationType\$Result", false, cl)
        }.getOrNull()
        val localLoadResultIf = runCatching {
            Class.forName("org.gradle.caching.internal.operations.BuildCacheLocalLoadBuildOperationType\$Result", false, cl)
        }.getOrNull()
        val unpackDetailsIf = runCatching {
            Class.forName("org.gradle.caching.internal.operations.BuildCacheArchiveUnpackBuildOperationType\$Details", false, cl)
        }.getOrNull()
        val unpackResultIf = runCatching {
            Class.forName("org.gradle.caching.internal.operations.BuildCacheArchiveUnpackBuildOperationType\$Result", false, cl)
        }.getOrNull()
        val packResultIf = runCatching {
            Class.forName("org.gradle.caching.internal.operations.BuildCacheArchivePackBuildOperationType\$Result", false, cl)
        }.getOrNull()

        class OpStat {
            val count = AtomicLong(0)
            val sumMs = AtomicLong(0)
            val maxMs = AtomicLong(0)
            fun record(durMs: Long) {
                count.incrementAndGet()
                sumMs.addAndGet(durMs)
                var prev = maxMs.get()
                while (durMs > prev && !maxMs.compareAndSet(prev, durMs)) {
                    prev = maxMs.get()
                }
            }
        }

        val statsByType = ConcurrentHashMap<String, OpStat>()
        val statsByOutcome = ConcurrentHashMap<String, OpStat>()
        val taskDurations = ConcurrentHashMap<String, Pair<String, Long>>()

        val localCacheHits = AtomicLong(0)
        val localCacheMisses = AtomicLong(0)
        val localCacheHitBytes = AtomicLong(0)
        val unpackArchiveBytes = AtomicLong(0)
        val unpackEntryCount = AtomicLong(0)
        val packArchiveBytes = AtomicLong(0)
        val packEntryCount = AtomicLong(0)
        val written = AtomicBoolean(false)

        fun jsonEscape(s: String): String = buildString(s.length + 8) {
            for (ch in s) {
                when (ch) {
                    '\\' -> append("\\\\")
                    '"' -> append("\\\"")
                    '\n' -> append("\\n")
                    '\r' -> append("\\r")
                    '\t' -> append("\\t")
                    else -> append(ch)
                }
            }
        }

        fun resolveTypeName(details: Any?, result: Any?, displayName: String?): String {
            fun interfaceType(obj: Any?): String? {
                if (obj == null) return null
                var c: Class<*>? = obj.javaClass
                while (c != null) {
                    for (iface in c.interfaces) {
                        if (iface.name.contains("BuildOperationType")) {
                            return iface.name.substringBefore("\$Details").substringBefore("\$Result")
                        }
                    }
                    c = c.superclass
                }
                return obj.javaClass.name
            }
            interfaceType(details)?.let { return it }
            interfaceType(result)?.let { return it }
            if (!displayName.isNullOrBlank()) {
                val dn = displayName
                return when {
                    dn.startsWith("Snapshot task inputs") -> "DISPLAY:SnapshotTaskInputs"
                    dn.startsWith("Snapshot ") -> "DISPLAY:SnapshotOther"
                    dn.startsWith("Unpack build cache") -> "DISPLAY:UnpackBuildCache"
                    dn.startsWith("Load entry") -> "DISPLAY:LoadCacheEntry"
                    dn.startsWith("Task :") -> "DISPLAY:Task"
                    else -> "DISPLAY:" + dn.take(40)
                }
            }
            return "UNKNOWN"
        }

        fun flushJson() {
            if (!written.compareAndSet(false, true)) return
            runCatching {
                val sb = StringBuilder(16384)
                sb.append("{\n")
                sb.append("  \"gradleVersion\": \"").append(jsonEscape(gradle.gradleVersion)).append("\",\n")
                sb.append("  \"cacheMetrics\": {\n")
                sb.append("    \"localHits\": ").append(localCacheHits.get()).append(",\n")
                sb.append("    \"localMisses\": ").append(localCacheMisses.get()).append(",\n")
                sb.append("    \"localHitBytes\": ").append(localCacheHitBytes.get()).append(",\n")
                sb.append("    \"unpackArchiveBytes\": ").append(unpackArchiveBytes.get()).append(",\n")
                sb.append("    \"unpackEntryCount\": ").append(unpackEntryCount.get()).append(",\n")
                sb.append("    \"packArchiveBytes\": ").append(packArchiveBytes.get()).append(",\n")
                sb.append("    \"packEntryCount\": ").append(packEntryCount.get()).append("\n")
                sb.append("  },\n")

                sb.append("  \"taskOutcomes\": {\n")
                val outcomes = statsByOutcome.entries.sortedBy { it.key }
                outcomes.forEachIndexed { idx, (k, v) ->
                    sb.append("    \"").append(jsonEscape(k)).append("\": {")
                    sb.append("\"count\": ").append(v.count.get())
                    sb.append(", \"sumMs\": ").append(v.sumMs.get())
                    sb.append(", \"maxMs\": ").append(v.maxMs.get()).append("}")
                    if (idx < outcomes.lastIndex) sb.append(",")
                    sb.append("\n")
                }
                sb.append("  },\n")

                sb.append("  \"operations\": {\n")
                val ops = statsByType.entries.sortedByDescending { it.value.sumMs.get() }
                ops.forEachIndexed { idx, (k, v) ->
                    sb.append("    \"").append(jsonEscape(k)).append("\": {")
                    sb.append("\"count\": ").append(v.count.get())
                    sb.append(", \"sumMs\": ").append(v.sumMs.get())
                    sb.append(", \"maxMs\": ").append(v.maxMs.get()).append("}")
                    if (idx < ops.lastIndex) sb.append(",")
                    sb.append("\n")
                }
                sb.append("  },\n")

                sb.append("  \"slowestTasks\": [\n")
                val topTasks = taskDurations.entries.sortedByDescending { it.value.second }.take(25)
                topTasks.forEachIndexed { idx, (path, pair) ->
                    sb.append("    {\"task\": \"").append(jsonEscape(path))
                    sb.append("\", \"outcome\": \"").append(jsonEscape(pair.first))
                    sb.append("\", \"durationMs\": ").append(pair.second).append("}")
                    if (idx < topTasks.lastIndex) sb.append(",")
                    sb.append("\n")
                }
                sb.append("  ]\n")
                sb.append("}\n")

                val outFile = File(outPath)
                outFile.parentFile?.mkdirs()
                outFile.writeText(sb.toString())
            }
        }

        val services = gradleInternalClass.getMethod("getServices").invoke(gradle)
        val manager = services.javaClass.getMethod("get", Class::class.java).invoke(services, listenerManagerClass)
        val addListener = listenerManagerClass.getMethod("addListener", listenerInterface)
        val removeListener = listenerManagerClass.getMethod("removeListener", listenerInterface)

        var proxyRef: Any? = null
        val proxy = Proxy.newProxyInstance(
            listenerInterface.classLoader,
            arrayOf(listenerInterface)
        ) { self, method, args ->
            when (method.name) {
                "equals" -> self === args?.firstOrNull()
                "hashCode" -> System.identityHashCode(self)
                "toString" -> "AbrBuildOpProfiler($outPath)"
                "finished" -> {
                    val descriptor = args?.getOrNull(0)
                    val finishEvent = args?.getOrNull(1)
                    if (descriptor != null && finishEvent != null) {
                        runCatching {
                            val startMs = (getStartTime.invoke(finishEvent) as? Number)?.toLong() ?: 0L
                            val endMs = (getEndTime.invoke(finishEvent) as? Number)?.toLong() ?: startMs
                            val durMs = (endMs - startMs).coerceAtLeast(0L)
                            val details = getDetails.invoke(descriptor)
                            val result = getResult.invoke(finishEvent)
                            val displayName = getDisplayName.invoke(descriptor) as? String

                            val typeName = resolveTypeName(details, result, displayName)
                            statsByType.computeIfAbsent(typeName) { OpStat() }.record(durMs)

                            if (executeTaskDetailsIf != null && executeTaskDetailsIf.isInstance(details)) {
                                val taskPath = runCatching {
                                    executeTaskDetailsIf.getMethod("getTaskPath").invoke(details) as? String
                                }.getOrNull() ?: (displayName ?: "unknown")
                                val skipMsg = if (executeTaskResultIf != null && executeTaskResultIf.isInstance(result)) {
                                    runCatching {
                                        executeTaskResultIf.getMethod("getSkipMessage").invoke(result) as? String
                                    }.getOrNull()
                                } else null
                                val outcome = if (skipMsg.isNullOrBlank()) "EXECUTED" else skipMsg
                                statsByOutcome.computeIfAbsent(outcome) { OpStat() }.record(durMs)
                                taskDurations[taskPath] = Pair(outcome, durMs)
                            }

                            if (localLoadResultIf != null && localLoadResultIf.isInstance(result)) {
                                val hit = runCatching {
                                    localLoadResultIf.getMethod("isHit").invoke(result) as? Boolean
                                }.getOrNull() ?: false
                                if (hit) {
                                    localCacheHits.incrementAndGet()
                                    val sz = runCatching {
                                        localLoadResultIf.getMethod("getArchiveSize").invoke(result) as? Number
                                    }.getOrNull()?.toLong() ?: 0L
                                    localCacheHitBytes.addAndGet(sz)
                                } else {
                                    localCacheMisses.incrementAndGet()
                                }
                            }

                            if (unpackDetailsIf != null && unpackDetailsIf.isInstance(details)) {
                                val sz = runCatching {
                                    unpackDetailsIf.getMethod("getArchiveSize").invoke(details) as? Number
                                }.getOrNull()?.toLong() ?: 0L
                                unpackArchiveBytes.addAndGet(sz)
                            }
                            if (unpackResultIf != null && unpackResultIf.isInstance(result)) {
                                val entries = runCatching {
                                    unpackResultIf.getMethod("getArchiveEntryCount").invoke(result) as? Number
                                }.getOrNull()?.toLong() ?: 0L
                                unpackEntryCount.addAndGet(entries)
                            }
                            if (packResultIf != null && packResultIf.isInstance(result)) {
                                val sz = runCatching {
                                    packResultIf.getMethod("getArchiveSize").invoke(result) as? Number
                                }.getOrNull()?.toLong() ?: 0L
                                val entries = runCatching {
                                    packResultIf.getMethod("getArchiveEntryCount").invoke(result) as? Number
                                }.getOrNull()?.toLong() ?: 0L
                                packArchiveBytes.addAndGet(sz)
                                packEntryCount.addAndGet(entries)
                            }

                            if (typeName.endsWith("RunBuildBuildOperationType")) {
                                flushJson()
                                proxyRef?.let { runCatching { removeListener.invoke(manager, it) } }
                            }
                        }
                    }
                    null
                }
                else -> null
            }
        }
        proxyRef = proxy
        addListener.invoke(manager, proxy)
        Runtime.getRuntime().addShutdownHook(Thread {
            flushJson()
            proxyRef?.let { runCatching { removeListener.invoke(manager, it) } }
        })
    } catch (t: Throwable) {
        System.err.println("[abr-profiler] Warning: could not attach BuildOperationListener: $t")
    }
}
