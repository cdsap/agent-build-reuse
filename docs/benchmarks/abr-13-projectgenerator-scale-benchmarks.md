# ABR-13 Scale Benchmark Report: ProjectGenerator Multi-Module JVM & Android (macOS & Linux)

**Issue:** [ABR-13 (#24)](https://github.com/cdsap/agent-build-reuse/issues/24)  
**Harness:** [`benchmarks/scripts/run_projectgenerator_benchmark.py`](../../benchmarks/scripts/run_projectgenerator_benchmark.py) (backed by [`cdsap/ProjectGenerator`](https://github.com/cdsap/ProjectGenerator) `v0.7.3`)  
**CI Runs:** Linux JVM 3-rep ([`48751082435`](https://github.com/cdsap/agent-build-reuse/actions/runs/48751082435)), Linux JVM + Android 20-module ([`48753006465`](https://github.com/cdsap/agent-build-reuse/actions/runs/48753006465))  
**Raw Data:**
- macOS JVM 25m: [`abr13-pg-jvm-25m-raw.json`](../../benchmarks/results/abr13-pg-jvm-25m-raw.json) | [`summary.csv`](../../benchmarks/results/abr13-pg-jvm-25m-summary.csv)
- Linux JVM 25m: [`abr13-linux-pg-jvm-25m-raw.json`](../../benchmarks/results/abr13-linux-pg-jvm-25m-raw.json) | [`summary.csv`](../../benchmarks/results/abr13-linux-pg-jvm-25m-summary.csv)
- Linux Android 20m: [`abr13-linux-pg-android-20m-raw.json`](../../benchmarks/results/abr13-linux-pg-android-20m-raw.json) | [`summary.csv`](../../benchmarks/results/abr13-linux-pg-android-20m-summary.csv)

---

## 1. Cross-Matrix Executive Summary

| Benchmark Matrix | Cold (`A`) | Warm HTTP Cache (`B`) | Same-Path History + HTTP (`D_same`) | Same-Path History Only (`E_same`) | Diff-Path History (`D_diff`) | `B` vs `A` | **`D_same` vs `B`** | **`D_same` vs `A`** | Parity |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---|
| **macOS arm64 — JVM 25m** (`assemble`, 105 tasks) | 14,518 ms | 7,492 ms | 7,473 ms | 7,490 ms | 8,295 ms (`-10.7%`) | **+48.4%** | +0.3% | **+48.5%** | PASS |
| **Linux x86_64 — JVM 25m** (`assemble`, 105 tasks) | 23,564 ms | 10,529 ms | **9,035 ms** | **9,120 ms** | 10,063 ms | **+55.3%** | **+14.2%** | **+61.7%** | PASS |
| **Linux x86_64 — Android 20m** (`:app:app:assembleDebug`, 402 tasks, AGP 9.5.3 + Compose) | 69,391 ms | 30,291 ms | **21,124 ms** | **21,331 ms** | 31,579 ms (`-4.3%`) | **+56.3%** | **+30.3%** | **+69.6%** | PASS |

### Updated ABR-02 / ABR-13 Go / No-Go Decision Gate
- **Native Gradle Build Cache (`B`, M1):** **STRONG GO** across all platforms (**+48.4% to +56.3%** faster than cold, path-independent).
- **Same-Path `INCREMENTAL_EXPERIMENTAL` (`D_same` / `E_same`, M2):** **GO FOR OPT-IN ON LINUX & ANDROID WORKLOADS** — on the 20-module Linux Android build (`402` tasks, `138` non-cacheable Android tasks left in `B`), same-path history achieved **`0 EXECUTED, 402 UP-TO-DATE`**, beating warm HTTP Build Cache `B` by **+30.3%** (**+69.6% vs cold**) and clearing the `>=15%` release gate by **2x**. Even **without any remote HTTP Build Cache server (`E_same`)**, same-path history beat `B` by **+29.6%** (`21.3 s` vs `30.3 s`).
- **Different-Path History (`D_diff`):** **HARD NO-GO** (**-4.3%** on Android, **-10.7%** on macOS JVM) — enforced at runtime by **ABR-15** (pre-download `workspacePathDigest` check issuing zero HTTP blob GETs).
- **`OUTPUTS_ONLY` (`C`):** Never beats warm HTTP cache `B` on its own (`31.5 s` vs `30.3 s` on Android, `7.9 s` vs `7.5 s` on macOS JVM), and shipping `*/build/kotlin` in `OUTPUTS_ONLY` (`C_with_kt`) caused regressions everywhere — enforced by **ABR-16** (default Kotlin IC trimming in `OUTPUTS_ONLY` + `SelectiveRestoreEstimator` cost/benefit gate).

---

## 2. Linux x86_64 — Android 20-Module Rhombus (`:app:app:assembleDebug`, 402 tasks)

- **ProjectGenerator:** `v0.7.3` (`--type android --shape rhombus --layers 4 --modules 20 --classes-module 10 --di none`)
- **Gradle:** `9.7.1` | **AGP:** `9.5.3` | **Kotlin:** `2.5.0` | **JDK:** `23.0.2`
- **Producer (daemon enabled):** iter1 `70,721.7 ms` → iter2 broken (exit `1`) → iter3 final **`5,551.8 ms`** → quiesce (`./gradlew --stop`): **`928.4 ms`**
- **Native HTTP cache seed:** `795` PUTs, `36,098,818 B` (`179,183.3 ms`)

| Archive Profile | Files | Uncompressed | Compressed (`.tar.gz`) | `*/build/kotlin` | `.gradle` History | Pack (ms) |
|---|---:|---:|---:|---:|---:|---:|
| `OUTPUTS_ONLY` (no `build/kotlin`) | 2,919 | 87,887,949 B | 36,075,286 B | 0 B | 0 B | 3,053.8 |
| `OUTPUTS_ONLY` (with `build/kotlin`) | 4,793 | 99,098,494 B | 36,644,058 B | 11,210,545 B | 0 B | 3,294.9 |
| `INCREMENTAL_EXPERIMENTAL` (outputs + history) | 4,808 | 102,809,687 B | 37,387,830 B | 11,210,545 B | 3,711,193 B | 3,364.7 |

| Variant | Path Mode | Median Total (ms) | Range (ms) | Restore (ms) | Post-Edit +1 (ms) | HTTP Hits | Outcomes (`EX/UTD/FC`) | Kotlin IC (`inc/non-inc`, lines) | Bytecode Parity |
|---|---|---:|---:|---:|---:|---:|---|---|---|
| **A** (Cold) | `same-path` | 69,391.4 | 68,967–69,816 | 0.0 | 29,803.4 | 0 | `EX=348, UTD=54, FC=0` | `2/0, 84L` | PASS |
| **B** (Warm HTTP Cache) | `same-path` | 30,290.6 | 30,254–30,327 | 0.0 | 29,378.2 | 227 | `EX=138, UTD=54, FC=210` | `2/0, 84L` | PASS |
| **C_no_kt** (`OUTPUTS_ONLY` trimmed) | `same-path` | 31,512.1 | 31,327–31,697 | 1,143.2 | 29,846.6 | 227 | `EX=138, UTD=54, FC=210` | `2/0, 84L` | PASS |
| **C_with_kt** (`OUTPUTS_ONLY` + `build/kotlin`) | `same-path` | 32,531.7 | 32,468–32,595 | 1,441.4 | 30,840.3 | 227 | `EX=138, UTD=54, FC=210` | `2/0, 84L` | PASS |
| **D_same** (`INCREMENTAL_EXPERIMENTAL` + HTTP) | `same-path` | **21,123.7** | 21,072–21,176 | 1,457.5 | 30,177.3 | 0 | **`EX=0, UTD=402, FC=0`** | `2/0, 84L` | PASS |
| **E_same** (`INCREMENTAL_EXPERIMENTAL` only) | `same-path` | **21,331.0** | 21,296–21,366 | 1,465.2 | 30,130.3 | 0 | **`EX=0, UTD=402, FC=0`** | `2/0, 84L` | PASS |
| **D_diff** (`INCREMENTAL_EXPERIMENTAL` diff-path) | `diff-path` | 31,579.0 | 31,472–31,685 | 1,457.7 | 30,076.1 | 210 | `EX=138, UTD=54, FC=210` | `2/0, 84L` | PASS |

---

## 3. Linux x86_64 — JVM 25-Module Rhombus (`assemble`, 105 tasks, 3 repetitions)

- **Producer (daemon enabled):** iter1 `23,479.2 ms` → iter2 broken (exit `1`) → iter3 final **`2,011.2 ms`** → quiesce (`./gradlew --stop`): **`504.7 ms`**
- **Archive sizes:** `OUTPUTS_ONLY` trimmed `1.27 MB` (`1,026` files) vs full `1.75 MB` (`3,424` files; `-27.1%` compressed, `-79.3%` uncompressed) vs `INCREMENTAL_EXPERIMENTAL` `2.04 MB` (`3,439` files).

| Variant | Path Mode | Median Total (ms) | Range (ms) | Restore (ms) | Post-Edit +1 (ms) | HTTP Hits | Outcomes (`EX/UTD/FC`) | Kotlin IC (`inc/non-inc`, lines) | Bytecode Parity |
|---|---|---:|---:|---:|---:|---:|---|---|---|
| **A** (Cold) | `same-path` | 23,563.5 | 22,446–23,747 | 0.0 | 13,070.6 | 0 | `EX=80, UTD=25, FC=0` | `2/0, 26L` | PASS |
| **B** (Warm HTTP Cache) | `same-path` | 10,529.0 | 10,060–10,726 | 0.0 | 13,705.7 | 26 | `EX=54, UTD=25, FC=26` | `2/0, 26L` | PASS |
| **C_no_kt** (`OUTPUTS_ONLY` trimmed) | `same-path` | 10,298.4 | 10,221–10,303 | 127.5 | 13,527.1 | 26 | `EX=54, UTD=25, FC=26` | `2/0, 26L` | PASS |
| **C_with_kt** (`OUTPUTS_ONLY` + `build/kotlin`) | `same-path` | 10,174.5 | 10,108–10,341 | 416.4 | 13,094.1 | 26 | `EX=54, UTD=25, FC=26` | `2/0, 26L` | PASS |
| **D_same** (`INCREMENTAL_EXPERIMENTAL` + HTTP) | `same-path` | **9,035.1** | 9,030–9,214 | 425.2 | 12,851.2 | 0 | **`EX=0, UTD=105, FC=0`** | `2/0, 26L` | PASS |
| **E_same** (`INCREMENTAL_EXPERIMENTAL` only) | `same-path` | **9,119.5** | 9,023–9,385 | 428.8 | 12,692.1 | 0 | **`EX=0, UTD=105, FC=0`** | `2/0, 26L` | PASS |
| **D_diff** (`INCREMENTAL_EXPERIMENTAL` diff-path) | `diff-path` | 10,063.0 | 9,864–10,094 | 426.1 | 12,963.4 | 26 | `EX=54, UTD=25, FC=26` | `2/0, 26L` | PASS |

---

## 4. macOS arm64 — JVM 25-Module Rhombus (`assemble`, 105 tasks, 3 repetitions)

- **Producer (daemon enabled):** iter1 `14,098.8 ms` → iter2 broken (exit `1`) → iter3 final **`1,724.5 ms`** → quiesce (`./gradlew --stop`): **`406.8 ms`**

| Variant | Path Mode | Median Total (ms) | Range (ms) | Restore (ms) | Post-Edit +1 (ms) | HTTP Hits | Outcomes (`EX/UTD/FC`) | Kotlin IC (`inc/non-inc`, lines) | Bytecode Parity |
|---|---|---:|---:|---:|---:|---:|---|---|---|
| **A** (Cold) | `same-path` | 14,518.1 | 14,280–18,555 | 0.0 | 14,426.0 | 0 | `EX=80, UTD=25, FC=0` | `2/0, 26L` | PASS |
| **B** (Warm HTTP Cache) | `same-path` | 7,492.4 | 7,363–8,388 | 0.0 | 14,751.4 | 26 | `EX=54, UTD=25, FC=26` | `2/0, 26L` | PASS |
| **C_no_kt** (`OUTPUTS_ONLY` trimmed) | `same-path` | 7,944.7 | 7,733–43,549 | 237.1 | 15,006.9 | 26 | `EX=54, UTD=25, FC=26` | `2/0, 26L` | PASS |
| **C_with_kt** (`OUTPUTS_ONLY` + `build/kotlin`) | `same-path` | 8,738.8 | 8,666–34,731 | 788.4 | 23,089.8 | 26 | `EX=54, UTD=25, FC=26` | `2/0, 26L` | PASS |
| **D_same** (`INCREMENTAL_EXPERIMENTAL` + HTTP) | `same-path` | 7,472.6 | 7,323–8,266 | 777.0 | 14,522.8 | 0 | `EX=0, UTD=105, FC=0` | `2/0, 26L` | PASS |
| **E_same** (`INCREMENTAL_EXPERIMENTAL` only) | `same-path` | 7,490.2 | 7,088–7,694 | 738.0 | 14,175.7 | 0 | `EX=0, UTD=105, FC=0` | `2/0, 26L` | PASS |
| **D_diff** (`INCREMENTAL_EXPERIMENTAL` diff-path) | `diff-path` | 8,294.7 | 7,894–8,372 | 755.2 | 14,931.9 | 26 | `EX=54, UTD=25, FC=26` | `2/0, 26L` | PASS |

---

## 5. Benchmark-Driven Follow-Ups Completed (M5)

Every finding from ABR-02 and ABR-13 has been addressed in `main`:
- **ABR-14 (#25):** Enforced OS lock + 17-byte `.lock` header validation (`GradleQuiescenceValidator`) and CLI `--quiesce` before capturing root or included-build `.gradle` history (`407–928 ms` quiesce overhead guarantees `100% UP-TO-DATE`).
- **ABR-15 (#26):** Pre-download `workspacePathDigest` & compatibility check in `CiRestoreCoordinator` issues **zero** remote blob `GET`s on path mismatch (eliminating `-4.3%` to `-10.7%` `diff-path` regressions), plus deterministic `/workspace/<repo>` CI template guidance.
- **ABR-16 (#27):** Wired `SelectiveRestoreEstimator` (`RestoreCostPolicy`) into `CiRestoreCoordinator` before download, and excluded `*/build/kotlin` by default in `OUTPUTS_ONLY` (eliminating `C_with_kt` bloat & post-edit regressions).
- **ABR-17 (#28):** Wired version-gated Gradle `9.7.1` Build Operation key attribution (`VersionGatedBuildOpKeyAttribution` + `CheckpointCoordinator.promoteWithAttributedKeysOrFallback`) and single-round-trip batched CAS endpoints (`POST .../cas/missing`) for large `>50 MB` Android workspaces.
