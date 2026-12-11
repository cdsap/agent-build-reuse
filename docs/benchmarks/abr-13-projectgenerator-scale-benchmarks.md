# ABR-13 Scale Benchmark Report: ProjectGenerator Multi-Module JVM & Android

**Issue:** [ABR-13 (#24)](https://github.com/cdsap/agent-build-reuse/issues/24)  
**Harness:** [`benchmarks/scripts/run_projectgenerator_benchmark.py`](../../benchmarks/scripts/run_projectgenerator_benchmark.py) (backed by [`cdsap/ProjectGenerator`](https://github.com/cdsap/ProjectGenerator) `v0.7.3`)  
**Raw Data (25-module JVM):** [`benchmarks/results/abr13-pg-jvm-25m-raw.json`](../../benchmarks/results/abr13-pg-jvm-25m-raw.json), [`benchmarks/results/abr13-pg-jvm-25m-summary.csv`](../../benchmarks/results/abr13-pg-jvm-25m-summary.csv)  
**Linux JVM & Android CI Matrix:** [`.github/workflows/abr02-benchmark.yml`](../../.github/workflows/abr02-benchmark.yml)

## 1. Benchmark Setup

Generated on-the-fly with `ProjectGenerator v0.7.3`:
- **Topology:** `25` Kotlin/JVM modules across `4` layers (`rhombus` shape: `core/*`, `feature/*`, `domain/*`, `repository/*`, `:app:app`) + included build `:build-logic:convention` (**26 modules**, `15` classes/module = **375 Kotlin classes**)
- **Gradle:** `9.7.1` (`--no-daemon --no-configuration-cache` on fresh CI consumers; daemon-enabled on producer with explicit `./gradlew --stop` quiescence)
- **Host:** `Darwin / arm64` | **JDK:** Temurin `25.0.4.1` | **Repetitions:** `3`
- **Tasks:** `assemble` (`105` tasks total across root + included build)
- **Correctness Verification:** Timestamp-independent SHA-256 of every `.class`/entry across all `25` produced JARs (both identical and post-edit `+1` source builds), plus Kotlin Build Reports (`-Pkotlin.build.report.output=FILE`).

## 2. Producer Workflow & Archive Footprint

- **Producer (daemon enabled):** iter1 (valid): `14,098.8 ms` → iter2 (broken syntax): exit `1` → iter3 (final valid): **`1,724.5 ms`** → quiesce (`./gradlew --stop`): **`406.8 ms`**.
- **Native HTTP Cache Seed:** `100` PUTs, `985,826 B` (`22,643.9 ms`).

| Archive Profile | Files | Uncompressed | Compressed (`.tar.gz`) | `*/build/kotlin` | `.gradle` History | Pack (ms) |
|---|---:|---:|---:|---:|---:|---:|
| `OUTPUTS_ONLY` (no `build/kotlin`) | 1,026 | 3,415,070 B | 1,277,380 B | 0 B | 0 B | 276.4 |
| `OUTPUTS_ONLY` (with `build/kotlin`) | 3,502 | 16,615,239 B | 1,793,930 B | 13,200,169 B | 0 B | 529.8 |
| `INCREMENTAL_EXPERIMENTAL` (outputs + history) | 3,517 | 17,997,566 B | 2,111,326 B | 13,200,169 B | 1,382,327 B | 543.2 |

## 3. Consumer Results (25-Module JVM Rhombus, Median of 3)

| Variant | Path Mode | Median Total (ms) | Range (ms) | Restore (ms) | Post-Edit +1 (ms) | HTTP Hits | Outcomes (`EX/UTD/FC`) | Kotlin IC (`inc/non-inc`, lines) | Bytecode Parity |
|---|---|---:|---:|---:|---:|---:|---|---|---|
| **A** (Cold) | `same-path` | 14,518.1 | 14,280–18,555 | 0.0 | 14,426.0 | 0 | `EX=80, UTD=25, FC=0` | `2/0, 26L` | PASS |
| **B** (Warm HTTP Cache) | `same-path` | 7,492.4 | 7,363–8,388 | 0.0 | 14,751.4 | 26 | `EX=54, UTD=25, FC=26` | `2/0, 26L` | PASS |
| **C_no_kt** (`OUTPUTS_ONLY` trimmed) | `same-path` | 7,944.7 | 7,733–43,549 | 237.1 | 15,006.9 | 26 | `EX=54, UTD=25, FC=26` | `2/0, 26L` | PASS |
| **C_with_kt** (`OUTPUTS_ONLY` + `build/kotlin`) | `same-path` | 8,738.8 | 8,666–34,731 | 788.4 | 23,089.8 | 26 | `EX=54, UTD=25, FC=26` | `2/0, 26L` | PASS |
| **D_same** (`INCREMENTAL_EXPERIMENTAL` + HTTP) | `same-path` | 7,472.6 | 7,323–8,266 | 777.0 | 14,522.8 | 0 | `EX=0, UTD=105, FC=0` | `2/0, 26L` | PASS |
| **E_same** (`INCREMENTAL_EXPERIMENTAL` only) | `same-path` | 7,490.2 | 7,088–7,694 | 738.0 | 14,175.7 | 0 | `EX=0, UTD=105, FC=0` | `2/0, 26L` | PASS |
| **D_diff** (`INCREMENTAL_EXPERIMENTAL` diff-path) | `diff-path` | 8,294.7 | 7,894–8,372 | 755.2 | 14,931.9 | 26 | `EX=54, UTD=25, FC=26` | `2/0, 26L` | PASS |

## 4. Empirical Conclusions Driving ABR-14 through ABR-17

1. **Native HTTP Build Cache (`B`) is a massive, path-independent win (+48.4% faster than Cold `A`):** `7,492.4 ms` vs `14,518.1 ms`, with `26 FROM-CACHE` hits and zero archive restore overhead.
2. **Excluding `*/build/kotlin` from `OUTPUTS_ONLY` is mandatory (ABR-16):**
   - `*/build/kotlin` accounted for **73.3%** of uncompressed archive bytes (`13.2 MB` / `2,476` files).
   - Restoring `*/build/kotlin` without matching execution history (`C_with_kt`) caused **3.3x slower restore** (`788 ms` vs `237 ms`), **+16.6% slower total build** vs `B`, and **+54% slower post-edit builds** (`23,090 ms` vs `15,007 ms`).
   - Trimming `*/build/kotlin` in `OUTPUTS_ONLY` (`C_no_kt`) cut file count by **71%**, uncompressed size by **79.4%**, compressed size by **28.8%**, and eliminated the post-edit regression.
3. **Different-path history transfer regresses by -10.7% (ABR-15 & ABR-16):** `D_diff` spent `755 ms` restoring 3,517 files only to achieve 0% history reuse (`8,294.7 ms` vs `7,492.4 ms` for `B`). CI MUST reject path-mismatched history **before** downloading blobs and gate project-state restore with `SelectiveRestoreEstimator`.
4. **Same-path history transfer (`D_same` / `E_same`) achieves 100% task avoidance (`0 EXECUTED, 105 UP-TO-DATE`) and matches warm HTTP cache even WITHOUT a remote cache server (`E_same`: `7,490.2 ms`, +48.4% vs Cold `A`):**
   - Including `build-logic/.gradle` history alongside root `.gradle` history avoided rebuilding `:build-logic:convention` too.
   - Producer daemon quiescence (`./gradlew --stop`) cost only **`406.8 ms`** while guaranteeing `105/105 UP-TO-DATE` validity (validating ABR-14's quiescence guard).
   - On pure Kotlin/JVM `assemble`, remaining non-cacheable `jar`/`assemble` tasks took ~750 ms (offsetting the 777 ms unpack time of `D_same` vs `B`). Android multi-module builds with heavy non-cacheable DEX/packaging/resource tasks are queued via `.github/workflows/abr02-benchmark.yml` (`pg-android-scale`).
5. **Kotlin Incremental Compilation verified (`2/0, 26L`):** On the `+1` file edit in `:core:cart`, Kotlin compiled incrementally with `0` non-incremental fallbacks and only `26` analyzed lines across all 25 modules (`100%` bytecode parity).
