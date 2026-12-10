# ABR-02 Spike Report: Incremental Project-State & Execution-History Transfer

**Issue:** [ABR-02 (#2)](https://github.com/cdsap/agent-build-reuse/issues/2)  
**Raw data:** [`benchmarks/results/abr02-jvm-raw.json`](../../benchmarks/results/abr02-jvm-raw.json), [`benchmarks/results/abr02-jvm-summary.csv`](../../benchmarks/results/abr02-jvm-summary.csv)  
**Harness:** [`benchmarks/scripts/run_abr02_spike.py`](../../benchmarks/scripts/run_abr02_spike.py)

## 1. Environment & Fixture

- **Gradle:** `9.7.1` (`--no-daemon`, `--no-configuration-cache` to simulate fresh CI JVMs)
- **JVM:** `openjdk version "21.0.12.1" 2026-08-18 LTS`
- **Host OS / Arch:** `Darwin / arm64` (Linux container Dockerfiles & GitHub Actions workflow are committed under `benchmarks/docker/` and `.github/workflows/abr02-benchmark.yml` for Linux & Android runner execution)
- **Measured repetitions per scenario:** `5`
- **JVM fixture:** `benchmarks/fixtures/jvm-multi-module` (3 modules: `:core-java`, `:feature-kotlin`, `:app`; Kotlin `2.4.0`, Java 17 toolchain; includes non-cacheable up-to-date `:feature-kotlin:generateFeatureManifest` and `@LocalState` `:feature-kotlin:updateLocalFeatureIndex`)
- **Android fixture:** `benchmarks/fixtures/android-multi-module` (pinned AGP `8.9.1`, Kotlin `2.1.10`, `compileSdk 35`) — committed with `benchmarks/docker/Dockerfile.android`; not executed on this host because no Android SDK/Docker daemon was available locally.

## 2. Producer Workflow & Archive Footprint

Producer ran 3 source iterations (`v1-iter1` valid → `v1-iter2-broken` intentional compile failure → `v1-final` valid) and quiesced (`--no-daemon`) before archiving:

- **HTTP cache seed (5 cacheable tasks):** `5` PUTs, `49698` bytes (`28521 ms`)
- **Producer iterations:** iter1 `28648 ms` → iter2 failed (exit `1`) → iter3 final `22963 ms`

| Profile | Files | Uncompressed | Compressed (`.tar.gz`) | Pack time |
|---|---:|---:|---:|---:|
| Outputs only (`C`) | 268 | 1,226,745 B | 58,272 B | 87.6 ms |
| Outputs + selected `.gradle` history (`D`/`E`) | 278 | 1,414,690 B | 84,450 B | 75.4 ms |

### Per-directory contribution (`outputs-and-history`)

| Relative path | Uncompressed bytes |
|---|---:|
| `app/build/kotlin` | 725,921 |
| `feature-kotlin/build/kotlin` | 453,264 |
| `.gradle/9.7.1/executionHistory` | 117,125 |
| `.gradle/9.7.1/fileHashes` | 51,103 |
| `.gradle/buildOutputCleanup` | 19,699 |
| `app/build/reports/tests` | 19,196 |
| `feature-kotlin/build/classes` | 10,208 |
| `feature-kotlin/build/libs` | 6,682 |
| `app/build/classes` | 3,191 |
| `core-java/build/classes` | 2,489 |
| `core-java/build/libs` | 2,377 |
| `app/build/libs` | 2,036 |
| `app/build/test-results` | 700 |
| `feature-kotlin/build/generated` | 321 |
| `core-java/build/tmp` | 234 |
| `feature-kotlin/build/local-state` | 76 |
| `feature-kotlin/build/tmp` | 25 |
| `app/build/tmp` | 25 |
| `.gradle/9.7.1/checksums` | 17 |
| `.gradle/9.7.1/fileChanges` | 1 |
| `core-java/build/generated` | 0 |

## 3. Measured Results (Same-Path vs Different-Path)

Legend: `EX` = `EXECUTED`, `UTD` = `UP-TO-DATE`, `FC` = `FROM-CACHE`, `NS` = `NO-SOURCE`, `SK` = `SKIPPED`.

### Same Checkout Path (`same-path`)

| Variant | Median Total (ms) | Range (ms) | Restore (ms) | Median Post-Edit (ms) | HTTP Hits | Identical Task Outcomes | Correct (Ident / Edit) |
|---|---:|---:|---:|---:|---:|---|---|
| **A** | 14071.5 | 13203–31538 | 0.0 | 12797.8 | 0 | `EX=13, UTD=3, FC=0, NS=7, SK=2` | PASS / PASS |
| **B** | 9389.8 | 9269–21998 | 0.0 | 12634.3 | 5 | `EX=7, UTD=4, FC=5, NS=7, SK=2` | PASS / PASS |
| **C** | 9355.8 | 9252–14796 | 63.5 | 12488.2 | 5 | `EX=7, UTD=4, FC=5, NS=7, SK=2` | PASS / PASS |
| **D** | 9055.1 | 8991–9599 | 64.2 | 12414.0 | 0 | `EX=0, UTD=16, FC=0, NS=7, SK=2` | PASS / PASS |
| **E** | 9096.4 | 9059–19987 | 67.4 | 12353.2 | 0 | `EX=0, UTD=16, FC=0, NS=7, SK=2` | PASS / PASS |
| **F** | 9079.3 | 8864–19770 | 0.0 | 12333.8 | 0 | `EX=0, UTD=16, FC=0, NS=7, SK=2` | PASS / PASS |

### Different Checkout Path (`diff-path`)

| Variant | Median Total (ms) | Range (ms) | Restore (ms) | Median Post-Edit (ms) | HTTP Hits | Identical Task Outcomes | Correct (Ident / Edit) |
|---|---:|---:|---:|---:|---:|---|---|
| **B** | 9213.1 | 9078–9675 | 0.0 | 12629.7 | 5 | `EX=7, UTD=4, FC=5, NS=7, SK=2` | PASS / PASS |
| **C** | 9268.5 | 9144–17561 | 65.3 | 12453.1 | 5 | `EX=7, UTD=4, FC=5, NS=7, SK=2` | PASS / PASS |
| **D** | 9267.7 | 9159–14563 | 65.9 | 12588.6 | 5 | `EX=7, UTD=4, FC=5, NS=7, SK=2` | PASS / PASS |
| **E** | 13621.5 | 13276–30924 | 68.3 | 12466.3 | 0 | `EX=13, UTD=3, FC=0, NS=7, SK=2` | PASS / PASS |

### Key Delta vs. Warm Remote Cache Baseline (`B`)

- **Same-path (`D` vs `B`):** `9055.1 ms` vs `9389.8 ms` (**+3.6%** median end-to-end change; `0` executed tasks / `16 UP-TO-DATE` vs `7` executed / `5 FROM-CACHE`).
- **Different-path (`D` vs `B`):** `9267.7 ms` vs `9213.1 ms` (**-0.6%** median end-to-end change; transferred execution history missed 100%, falling back to `5 FROM-CACHE` from the native HTTP cache).
- **Variant `C` (outputs-only):** Does not avoid task execution (`7 EXECUTED`, identical to `B`), though `@LocalState` files are preserved on disk (`warmLocalState=True`).

## 4. Critical Technical Findings

1. **Gradle execution history is strictly path-sensitive:** `.gradle/<version>/executionHistory/executionHistory.bin` and `fileHashes/fileHashes.bin` key snapshots by absolute workspace paths. Under identical checkout paths (`same-path`), **Variant D and E achieved `16/16 UP-TO-DATE` (`0 EXECUTED`)**, avoiding every non-cacheable task (`generateFeatureManifest`, `updateLocalFeatureIndex`, `jar`, `assemble`). Under a different checkout path (`diff-path`), transferred execution history produced **zero** `UP-TO-DATE` hits (`Variant E diff-path` fell back to full cold execution: `13 EXECUTED`).
2. **Quiesced `.lock` state headers are required for Gradle PersistentCache:** Stripping `*.lock` files from `.gradle/<ver>/` caused Gradle to treat `executionHistory.bin` as unclean and discard it (`without *.lock` diagnostic: `EX=13, UTD=3, FC=0, NS=7, SK=2`). Archiving history therefore requires **full daemon quiescence** before capturing the 17-byte lock state headers.
3. **Empty declared output directories matter:** Omitting empty output directories (e.g., `core-java/build/generated/sources/annotationProcessor/java/main`) caused `:core-java:compileJava` to miss `UP-TO-DATE` on restore; archiving directory entries inside the allowlist restored full `16/16 UP-TO-DATE` parity.
4. **Fixed JVM startup cost dominates small fixtures:** On a 3-module fixture with `--no-daemon`, Gradle JVM + KGP boot time (~9–15s) outweighs the ~1–4s of actual task work saved, explaining why wall-clock deltas on tiny projects are smaller than task-avoidance ratios. Larger JVM/Android projects with expensive non-cacheable packaging/dexing/linking tasks are where same-path history transfer has the highest leverage.

### Kotlin Incremental Compilation Evidence (Post-Edit `+1` Kotlin change)

_No Kotlin single-file build report lines captured; see raw JSON task maps for `:feature-kotlin:compileKotlin` and `:app:compileKotlin`._

## 5. Stale-State Negative Tests

| Test Case | Result | Details |
|---|---|---|
| Changed source input after restore | PASS | Re-executed affected tasks (`EX=9, UTD=7, FC=0, NS=7, SK=2`); outputs matched clean edited baseline |
| Deleted output files (`feature-manifest.txt`, `app.jar`) | PASS | Regenerated missing outputs (`EX=4, UTD=12, FC=0, NS=7, SK=2`); outputs matched clean baseline |
| Tampered archive bytes | PASS | Rejected pre-extract (`DIGEST_MISMATCH`); clean fallback matched baseline |
| Incompatible Gradle version metadata | PASS | Rejected pre-extract (`INCOMPATIBLE_GRADLE_VERSION`); clean fallback matched baseline |

## 6. Supported-State Compatibility Matrix

| State Path | Needed for `UP-TO-DATE`? | Portable Across Paths? | Policy in ABR-07 |
|---|---|---|---|
| `*/build/classes`, `*/build/libs`, `*/build/generated`, `*/build/kotlin`, `*/build/test-results`, `*/build/reports/tests`, `*/build/tmp` | Yes (task outputs) | Outputs portable; Gradle up-to-date check needs history | Allowed in `OUTPUTS_ONLY` (selected outputs) and `INCREMENTAL_EXPERIMENTAL` |
| `*/build/local-state` (`@LocalState`) | Preserves local task state | Task-dependent | Allowed in `OUTPUTS_ONLY` / `INCREMENTAL_EXPERIMENTAL` |
| `.gradle/<ver>/executionHistory/*` (incl. quiesced `.lock` header) | **Yes** | **No (exact workspace path required)** | `INCREMENTAL_EXPERIMENTAL` opt-in only, `requiresSameWorkspacePath = true` |
| `.gradle/<ver>/fileHashes/*`, `fileChanges/*`, `checksums/*` (incl. quiesced `.lock`) | **Yes** | **No (exact workspace path required)** | `INCREMENTAL_EXPERIMENTAL` opt-in only, `requiresSameWorkspacePath = true` |
| `.gradle/buildOutputCleanup/*` (incl. quiesced `.lock`) | **Yes** | **No (exact workspace path required)** | `INCREMENTAL_EXPERIMENTAL` opt-in only, `requiresSameWorkspacePath = true` |
| `.gradle/configuration-cache`, `GRADLE_USER_HOME`, `gc.properties`, credentials | No | No | **Excluded** |

## 7. Go / No-Go Decision Gate

**Decision:** **NO-GO for default history transfer on small JVM workloads; CONDITIONAL EXPERIMENTAL OPT-IN for same-path large/non-cacheable workloads**

- **Native Gradle Build Cache promotion (M1 / ABR-03..ABR-06):** **GO (Primary MVP pillar).** Works reliably across both identical and different checkout paths (`5/5 FROM-CACHE` hits) without path-sensitivity constraints.
- **Project-state `OUTPUTS_ONLY` profile (M2 / ABR-07):** **GO (Safe supported mode).** Does not provide Gradle `UP-TO-DATE` avoidance on its own, but safely transfers explicit output artifacts and `@LocalState` across workspaces.
- **Project-state `INCREMENTAL_EXPERIMENTAL` profile (M2 / ABR-07):** **OPT-IN EXPERIMENTAL ONLY, gated on exact workspace path (`requiresSameWorkspacePath = true`), matching Gradle/JDK/OS/arch, and quiesced producer capture.** Proven 100% correct across all identical, post-edit, and negative tests on `same-path` (`16/16 UP-TO-DATE`), and proven non-portable across different checkout paths (`diff-path`). Before promoting to default or claiming >=15% end-to-end savings, run the Linux Android multi-module fixture via `.github/workflows/abr02-benchmark.yml` where non-cacheable task work dominates JVM startup.
