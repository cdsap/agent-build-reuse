# Gradle 9.7.1 Internal Operation & JFR Profiling (`android/nowinandroid`)

This report measures the **aggregate cost of input/output snapshotting, local Build Cache unpacking, execution history operations, and non-cacheable task execution** across all tasks in Google's [`android/nowinandroid`](https://github.com/android/nowinandroid) (`2982e63cb691ad49cd009aab43dc206fee6699c2`, `:app:assembleDemoDebug`, 551 actionable tasks, 672 total task graph nodes).

Sections 2–4 are one instrumented pass with a 2 ms flight recorder attached ([Run `50014207175`](https://github.com/cdsap/agent-build-reuse/actions/runs/50014207175)). Section 3.1 repeats only the exact-commit pair ten times with the `BuildOperationListener` alone ([Run `50056443398`](https://github.com/cdsap/agent-build-reuse/actions/runs/50056443398)). Cite section 3.1 for magnitudes. The flight-recorder run is the mechanism trace.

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

### 3.1 Repeated exact-commit pairs (N=10, no flight recorder)

[Run `50056443398`](https://github.com/cdsap/agent-build-reuse/actions/runs/50056443398) repeated Warm Local Build Cache against Restored State ten times on one `ubuntu-latest` VM. Odd pairs ran the local-cache build first; even pairs ran the restored build first. Each consumer build used `--no-daemon --max-workers=3` and [`profile-gradle-ops.init.gradle.kts`](../../benchmarks/scripts/profile-gradle-ops.init.gradle.kts) only. The producer `~/.android/debug.keystore` stayed in place. Absolute milliseconds are lower than section 2 because the 2 ms flight recorder was not attached.

The listener recorded the same task outcomes on all 10 iterations: Warm Local Cache `317 FROM-CACHE / 237 EXECUTED / 75 UP-TO-DATE`; Restored State `629 UP-TO-DATE` and `0` cache hits. `SnapshotTaskInputs` stayed at 589 operations. Local cache loads stayed at 369 hits, 8,202 tar entries, 36.8 MB.

Medians below are paired. The delta column is the median of (restored − local) for that iteration, which is not the difference of the two medians. Share is the mean paired delta divided by the mean `ExecuteTask` gap.

| Phase | Warm Local Cache | Restored State | Median paired delta |
| --- | ---: | ---: | ---: |
| **CLI wall-clock** *(excl. restore)* | **29.53 s** (IQR 28.77–30.19, min 27.13, max 36.43) | **23.23 s** (IQR 22.94–23.42, min 21.67, max 23.89) | **−6.92 s** (mean −6.85 ± 2.60 s) |
| Local `agent-build-reuse restore` | — | **1.11 s** (IQR 1.10–1.19, min 1.01, max 2.01) | — |
| `RunBuild` | 27.10 s (IQR 26.61–28.07) | 21.10 s (IQR 20.85–21.31) | −6.10 s |
| `ConfigureBuild` | 11.77 s (IQR 11.49–12.09) | 11.66 s (IQR 11.37–11.84) | −0.19 s |
| **`RunRequestedWork`** | **9.01 s** (IQR 8.81–9.37, min 8.73, max 9.68) | **3.69 s** (IQR 3.58–3.82, min 3.42, max 3.88) | **−5.47 s** (mean −5.43 ± 0.35 s) |
| **`ExecuteTask` sum** | **23,950 ms** (IQR 23,421–24,642) | **9,698 ms** (IQR 9,562–10,073) | **−14,546 ms** |

| Mechanism | Warm Local Cache | Restored State | Median paired delta | Share of mean gap |
| --- | ---: | ---: | ---: | ---: |
| **1. `@TaskAction`** | 4,803 ms (IQR 4,604–4,928) | 0 ms | **−4,803 ms** | **33.2%** |
| **2. `SnapshotTaskInputs`** | 12,982 ms (IQR 12,512–13,586) | 8,464 ms (IQR 8,323–8,747) | **−4,556 ms** | **32.3%** |
| &nbsp;&nbsp;&nbsp;&nbsp;nested `CaptureMutableStateBeforeExecution` | 11,842 ms | 7,678 ms | −4,314 ms | — |
| &nbsp;&nbsp;&nbsp;&nbsp;immutable fingerprint + cache key | 1,086 ms | 798 ms | −276 ms | — |
| **3. `BuildCacheLocalLoad`** | 3,080 ms (IQR 3,036–3,124) | 0 ms | **−3,080 ms** | **21.4%** |
| &nbsp;&nbsp;&nbsp;&nbsp;nested unpack (8,202 entries, 36.8 MB) | 2,922 ms | 0 ms | −2,922 ms | — |
| &nbsp;&nbsp;&nbsp;&nbsp;cache file lookup and open | 152 ms (IQR 140–162) | 0 ms | −152 ms | — |
| **4. Execution history + post-exec output snap** | 3,154 ms (IQR 3,036–3,270) | 1,257 ms (IQR 1,145–1,393) | **−1,836 ms** | **13.2%** |
| **`ExecuteTask` total** | **23,950 ms** | **9,698 ms** | **−14,546 ms** | **100%** |

The four-way split still holds, and no single row is most of the gap. `@TaskAction` and snapshotting are close (33.2% and 32.3%). Restored snapshotting remains the bulk of restored worker time (8,464 / 9,698 ms) and is still cheaper than snapshotting after a cache unpack. Unpacking is 2,922 of the 3,080 ms cache-load median. Read-only history is about 2.5× cheaper than the local-cache history bucket (1,257 ms vs 3,154 ms).

| Iter | Order | Local wall | Restored wall (+ restore) | Local exec wall | Restored exec wall | Local `ExecuteTask` | Restored `ExecuteTask` |
| ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | local then restored | 36.43 s | 23.44 s (+1.11 s) | 9.37 s | 3.57 s | 24,536 ms | 9,551 ms |
| 2 | restored then local | 31.24 s | 22.97 s (+1.10 s) | 8.73 s | 3.72 s | 23,092 ms | 9,697 ms |
| 3 | local then restored | 30.29 s | 23.20 s (+1.19 s) | 8.81 s | 3.72 s | 23,382 ms | 9,885 ms |
| 4 | restored then local | 29.25 s | 23.25 s (+1.19 s) | 8.78 s | 3.52 s | 23,538 ms | 9,229 ms |
| 5 | local then restored | 29.82 s | 22.93 s (+1.10 s) | 9.19 s | 3.65 s | 24,144 ms | 9,595 ms |
| 6 | restored then local | 28.63 s | 21.67 s (+1.84 s) | 9.68 s | 3.87 s | 25,689 ms | 10,232 ms |
| 7 | local then restored | 27.13 s | 23.37 s (+1.08 s) | 8.83 s | 3.42 s | 23,755 ms | 9,035 ms |
| 8 | restored then local | 29.90 s | 22.62 s (+1.10 s) | 9.55 s | 3.63 s | 25,269 ms | 9,700 ms |
| 9 | local then restored | 29.18 s | 23.89 s (+1.01 s) | 9.37 s | 3.85 s | 24,678 ms | 10,136 ms |
| 10 | restored then local | 27.82 s | 23.84 s (+2.01 s) | 8.80 s | 3.88 s | 23,189 ms | 10,381 ms |

Iteration 1 is the slow local-cache wall-clock outlier (36.43 s). The restored execution wall stays inside 3.42–3.88 s.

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
