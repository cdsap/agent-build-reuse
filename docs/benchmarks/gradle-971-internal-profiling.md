# Gradle 9.7.1 Internal Operation & JFR Profiling (`android/nowinandroid`)

This report measures the **aggregate cost of input/output snapshotting, local Build Cache unpacking, execution history operations, and non-cacheable task execution** across all tasks in Google's [`android/nowinandroid`](https://github.com/android/nowinandroid) (`2982e63cb691ad49cd009aab43dc206fee6699c2`, `:app:assembleDemoDebug`, 551 actionable tasks, 672 total task graph nodes).

## 1. Methodology

All five consumer scenarios were executed sequentially on the **exact same `ubuntu-latest` VM** ([Run `50014207175`](https://github.com/cdsap/agent-build-reuse/actions/runs/50014207175)) from a fresh `git clone` at `/tmp/abr-profile/nia` using Gradle `9.7.1`, Temurin JDK `21.0.13`, `--no-daemon`, `--max-workers=3`, and the project's native Configuration Cache + Isolated Projects settings:

1. **Producer build (`153.29 s`):** Populated `~/.gradle/caches/build-cache-1` (`282` compressed cache entries, `38 MB` on disk) and produced `.gradle/9.7.1/executionHistory/executionHistory.bin` (`5.8 MB`) + `.gradle/9.7.1/fileHashes/fileHashes.bin` (`540 KB`), then captured a 16-shard `incremental-experimental` checkpoint (`7,225` files, `253.4 MB` uncompressed → `119.4 MB` fast-compressed in `1.57 s`, total CLI `2.65 s`).
2. **Dual instrumentation attached to every consumer build:**
   - **Gradle `BuildOperationListener`** ([`profile-gradle-ops.init.gradle.kts`](../../benchmarks/scripts/profile-gradle-ops.init.gradle.kts)): records exact wall-clock start/end timestamps (`ms`) and counts across all worker threads for `ExecuteTask`, `SnapshotTaskInputs`, `CaptureMutableStateBeforeExecutionStep`, `BuildCacheLocalLoad`, `BuildCacheArchiveUnpack`, `BuildCacheArchivePack`, `BuildCacheLocalStore`, `ExecuteTaskAction`, `ConfigureBuild`, `RunRequestedWork`, and `ConfigurationCacheLoad/Store`.
   - **2 ms JDK Flight Recorder** (`jdk.ExecutionSample` + `jdk.NativeMethodSample` at `2 ms` period, parsed by [`analyze_gradle_profile.py`](../../benchmarks/scripts/analyze_gradle_profile.py)): attributes Java CPU and native filesystem/decompression samples to Gradle 9.7.1 execution-engine steps.

> **Profiler overhead note:** Attaching 2 ms JFR + reflection `BuildOperationListener` adds roughly `~7–9 s` of uniform daemon startup/shutdown overhead across all runs (e.g., `33.08 s` profiled vs `22.8 s` unprofiled Gradle build), while preserving relative phase and worker-thread operation ratios on the same VM. Because all runs shared the same VM's `~/.android/debug.keystore`, `:app:validateSigningDemoDebug` and `:app:packageDemoDebug` also resolved `UP-TO-DATE` (`551/551` actionable tasks `UP-TO-DATE`).

---

## 2. Wall-Clock & Aggregate `BuildOperation` Breakdown

*Note on Gradle 9.7.1 operation nesting:* `CaptureMutableStateBeforeExecutionStep` executes **inside** `SnapshotTaskInputsBuildOperationType`, and `BuildCacheArchiveUnpackBuildOperationType` executes **inside** `BuildCacheLocalLoadBuildOperationType` (via `DirectoryBuildCacheService` → `TarBuildCacheEntryPacker`). Non-overlapping components of `ExecuteTask` are marked with **`[top-level]`** below.

| Phase / BuildOperation | Warm Local Cache (exact) | Restored State Only (exact) | Restored + Local Cache (exact) | Warm Local Cache (+1 Kotlin edit) | Restored Ancestor (+1 Kotlin edit) |
| --- | ---: | ---: | ---: | ---: | ---: |
| **CLI wall-clock duration** *(excl. restore)* | **40.45 s** | **33.08 s** *(+1.23 s local restore)* | **32.49 s** | **67.78 s** | **54.27 s** *(+1.13 s local restore)* |
| `RunBuild` (daemon wall-clock) | 37.23 s | 30.03 s | 29.56 s | 64.70 s | 51.23 s |
| `ConfigureBuild` (configuration phase wall) | 16.97 s | 15.98 s | 16.54 s | 16.31 s | 15.52 s |
| `ConfigurationCache` load / store | 1.02 s / 2.73 s | 1.21 s / 3.23 s | 0.96 s / 2.87 s | 1.07 s / 2.67 s | 1.16 s / 2.83 s |
| **`RunRequestedWork` (execution phase wall)** | **13.31 s** | **6.41 s (-51.8%)** | **5.90 s (-55.7%)** | **41.32 s** | **28.58 s (-30.8%)** |
| **`ExecuteTask` aggregate sum (3 workers)** | **35,211 ms** | **17,037 ms (-51.6%)** | **15,807 ms (-55.1%)** | **67,866 ms** | **42,944 ms (-36.7%)** |
| ↳ **`[top-level]` `SnapshotTaskInputs`** (589 ops) | **19,982 ms** *(56.7%)* | **15,032 ms** *(88.2%)* | **13,921 ms** *(88.1%)* | **19,090 ms** *(28.1%)* | **15,063 ms** *(35.1%)* |
| &nbsp;&nbsp;&nbsp;&nbsp;↳ nested `CaptureMutableStateBeforeExecution` (603 ops) | 18,545 ms | 13,673 ms | 12,549 ms | 17,575 ms | 13,497 ms |
| &nbsp;&nbsp;&nbsp;&nbsp;↳ immutable input fingerprinting + cache key | 1,437 ms | 1,359 ms | 1,372 ms | 1,515 ms | 1,566 ms |
| ↳ **`[top-level]` `BuildCacheLocalLoad`** (hits / ms) | 369 / **4,619 ms** *(13.1%)* | 0 / **0 ms** *(0%)* | 0 / **0 ms** *(0%)* | 358 / **4,244 ms** *(6.3%)* | 0 / **0 ms** *(0%)* |
| &nbsp;&nbsp;&nbsp;&nbsp;↳ nested `BuildCacheArchiveUnpack` (entries / MB / ms) | 8,202 / 36.8 MB / **4,480 ms** | 0 / 0 MB / 0 ms | 0 / 0 MB / 0 ms | 7,534 / 35.5 MB / **4,095 ms** | 0 / 0 MB / 0 ms |
| &nbsp;&nbsp;&nbsp;&nbsp;↳ local cache file lookup & open overhead | 139 ms | 0 ms | 0 ms | 149 ms | 0 ms |
| ↳ **`[top-level]` `ExecuteTaskAction`** (`@TaskAction` work) | **6,559 ms** *(18.6%)* | **0 ms** *(0%)* | **0 ms** *(0%)* | **40,399 ms** *(59.5%)* | **25,544 ms** *(59.5%)* |
| ↳ **`[top-level]` Execution history + post-exec output snap + cache store** | **4,051 ms** *(11.5%)* | **2,005 ms** *(11.8%)* | **1,886 ms** *(11.9%)* | **4,133 ms** *(6.1%)* | **2,337 ms** *(5.4%)* |

---

## 3. Where the Exact-Commit Time Gap Actually Comes From (`-18,174 ms` Worker Time / `-6.90 s` Execution Wall)

Comparing **Warm Local Build Cache (`35,211 ms` aggregate worker time; `13.31 s` execution wall)** against **Restored Project State (`17,037 ms` aggregate worker time; `6.41 s` execution wall)** across 3 workers reveals four distinct mechanisms—none of which dominates alone:

| Mechanism | Warm Local Cache | Restored State | Worker-Time Saved | Share of `18,174 ms` Gap |
| --- | ---: | ---: | ---: | ---: |
| **1. Non-cacheable `@TaskAction` execution** (`237` tasks → `0`) | `6,559 ms` | `0 ms` | **`-6,559 ms`** | **36.1%** |
| **2. Pre-execution snapshotting & hashing** (`SnapshotTaskInputs`) | `19,982 ms` | `15,032 ms` | **`-4,950 ms`** | **27.2%** |
| **3. Local Build Cache lookup & `tar.gz` unpacking** (`8,202` entries, `36.8 MB`) | `4,619 ms` | `0 ms` | **`-4,619 ms`** | **25.4%** |
| **4. Execution history B-tree I/O + post-exec output snapshotting** | `4,051 ms` | `2,005 ms` | **`-2,046 ms`** | **11.3%** |
| **Total aggregate worker time (`ExecuteTask`)** | **`35,211 ms`** | **`17,037 ms`** | **`-18,174 ms`** | **100.0%** |

### Key technical findings from the profile

1. **Snapshotting is the single largest remaining cost in a restored workspace—AND it is still `24.8%` cheaper than with a warm Build Cache (`15.03 s` vs `19.98 s`):**
   - Even when 100% of tasks resolve `UP-TO-DATE`, Gradle 9.7.1 spends **`15,032 ms`** (`88.2%` of all task-engine worker time) in `SnapshotTaskInputs` (`13,673 ms` in `CaptureMutableStateBeforeExecutionStep` walking `stat()` over task inputs and restored `build/` outputs).
   - However, Warm Local Cache spends **`19,982 ms`** (`+4,950 ms` more) in `SnapshotTaskInputs`! Why? Because on a fresh checkout without `.gradle/9.7.1/fileHashes/fileHashes.bin` (`540 KB`), every file unpacked from the 317 cache archives or written by the 237 executed tasks must be content-hashed from scratch as downstream tasks snapshot their inputs, whereas the restored workspace reuses `fileHashes.bin` entries whose `(mtime, size)` match the restored files.
2. **Local Build Cache `tar.gz` unpacking costs `4.48 s` of worker time (`8,202` entries, `36.8 MB` compressed):**
   - File lookup in `~/.gradle/caches/build-cache-1` is essentially free (`139 ms` across 369 hits = `0.38 ms/hit`), so local cache latency is almost entirely **Gzip decompression + Tar extraction + VFS registration (`4,480 ms`)**.
3. **Execution history (`5.8 MB` `executionHistory.bin`) is `2.0×` cheaper on read-only `UP-TO-DATE` verification than on cache/execute updates (`2,005 ms` vs `4,051 ms`):**
   - In Restored State, loading previous execution records from `executionHistory.bin` and running `DefaultExecutionStateChangeDetector` across all 629 `UP-TO-DATE` tasks takes only **`2,005 ms` aggregate (`~3.2 ms/task`)**.
   - In Warm Local Cache, Gradle must snapshot newly produced outputs after execution (`CaptureOutputsAfterExecutionStep`) and write 551 updated execution records back into `executionHistory.bin` (`StoreExecutionStateStep`), doubling residual engine time to **`4,051 ms`** and generating **`3.1×` more `BTreePersistentIndexedCache` JFR samples (`80` vs `26`)**.
4. **Combining `--build-cache` with restored state on an exact commit performs zero cache lookups (`0` hits, `0 ms`):**
   - Because `SkipUpToDateStep` precedes `BuildCacheStep` in Gradle 9.7.1's execution pipeline, enabling `--build-cache` on an exact restored workspace (`Restored + Local Cache`) never touches `build-cache-1` (`32.49 s` vs `33.08 s`, within run-to-run noise). The Build Cache only activates when a task misses `UP-TO-DATE`.
5. **On `+1 Kotlin edit` (`SettingsViewModel.kt`), restored state accelerates KSP & Kotlin compilation incrementally (`-24,922 ms` worker time / `-12.74 s` execution wall):**
   - Beyond skipping `4,244 ms` of cache unpacking and ~230 non-cacheable tasks in untouched modules (`16` executed tasks vs `246`), having previous outputs on disk turns `:app:kspDemoDebugKotlin` incremental (**`8,783 ms` → `2,054 ms`, `4.3×` faster**) and speeds up `:feature:settings:impl:compileDemoDebugKotlin` (**`8,796 ms` → `6,621 ms`**).

---

## 4. JFR Sample Summary (`2 ms` Period, Java + Native Samples)

| JFR Metric / Gradle 9.7.1 Class | Warm Local Cache (exact) | Restored State Only (exact) | Restored + Local Cache (exact) | Warm Local Cache (+1 edit) | Restored Ancestor (+1 edit) |
| --- | ---: | ---: | ---: | ---: | ---: |
| Total JFR samples (Java + Native) | 17,471 *(4,321 + 13,150)* | 13,985 *(3,157 + 10,828)* | 13,661 *(2,960 + 10,701)* | 30,708 *(7,006 + 23,702)* | 24,136 *(4,992 + 19,144)* |
| `BTreePersistentIndexedCache` (`fileHashes.bin` / `executionHistory.bin`) | **80** *(0.46%)* | **26** *(0.19%)* | **30** *(0.22%)* | **87** *(0.28%)* | **55** *(0.23%)* |
| `TarBuildCacheEntryPacker` + `BuildCacheStep` | **56** *(0.32%)* | **0** *(0%)* | **0** *(0%)* | **55** *(0.18%)* | **0** *(0%)* |
| Snapshotting, Fingerprinting & VFS Hashing | **62** *(0.35%)* | **117** *(0.84%)* | **96** *(0.70%)* | **56** *(0.18%)* | **98** *(0.41%)* |
| `StoreExecutionStateStep` + `CaptureOutputsAfterExecutionStep` | **10** *(0.06%)* | **0** *(0%)* | **0** *(0%)* | **4** *(0.01%)* | **0** *(0%)* |
| `DefaultExecutionStateChangeDetector` + `LoadPreviousExecutionStateStep` | **2** *(0.01%)* | **8** *(0.06%)* | **12** *(0.09%)* | **3** *(0.01%)* | **8** *(0.03%)* |
