# ABR-13 ProjectGenerator Scale Benchmark (JVM, 25 modules, rhombus)

## 1. Configuration & Environment
- **ProjectGenerator:** `v0.7.3` (`--type jvm --shape rhombus --layers 4 --modules 25 --classes-module 15 --di none`)
- **Gradle:** `9.7.1` (`--no-daemon --no-configuration-cache` on fresh CI consumers)
- **Tasks:** `assemble`
- **Host:** `Linux / x86_64` | **Java:** `openjdk version "23.0.2" 2025-01-21`
- **Measured repetitions:** `3`

## 2. Producer Workflow & Archive Breakdown
- **Producer daemon mode:** `True` (iter1: `23479.23 ms`, iter2 broken: exit `1`, iter3 final: `2011.24 ms`, quiesce `--stop`: `504.67 ms`)
- **Native HTTP cache seed:** `136` PUTs, `3,190,966` bytes (`56794.96 ms`)

| Archive Profile | Files | Uncompressed | Compressed (`.tar.gz`) | `*/build/kotlin` | `.gradle` History | Pack (ms) |
|---|---:|---:|---:|---:|---:|---:|
| `OUTPUTS_ONLY` (no `build/kotlin`) | 1026 | 3,415,053 B | 1,272,005 B | 0 B | 0 B | 191.87 |
| `OUTPUTS_ONLY` (with `build/kotlin`) | 3424 | 16,513,967 B | 1,745,636 B | 13,098,914 B | 0 B | 381.4 |
| `INCREMENTAL_EXPERIMENTAL` (outputs + history) | 3439 | 17,787,697 B | 2,041,307 B | 13,098,914 B | 1,273,730 B | 411.78 |

- `*/build/kotlin` share of `outputs_and_history`: **73.6%** uncompressed; excluding `*/build/kotlin` from `OUTPUTS_ONLY` shrinks compressed archive size by **27.1%** (`1,745,636 B` → `1,272,005 B`).

## 3. Consumer Benchmark Results (Median of Repetitions)

| Variant | Path Mode | Median Total (ms) | Range (ms) | Restore (ms) | Post-Edit +1 (ms) | HTTP Hits | Outcomes (`EX/UTD/FC`) | Kotlin IC (`inc/non-inc`, lines) | Parity |
|---|---|---:|---:|---:|---:|---:|---|---|---|
| **A** | `same-path` | 23563.5 | 22446–23747 | 0.0 | 13070.6 | 0 | `EX=80, UTD=25, FC=0` | `2/0, 26L` | PASS |
| **B** | `same-path` | 10529.0 | 10060–10726 | 0.0 | 13705.7 | 26 | `EX=54, UTD=25, FC=26` | `2/0, 26L` | PASS |
| **C_no_kt** | `same-path` | 10298.4 | 10221–10303 | 127.5 | 13527.1 | 26 | `EX=54, UTD=25, FC=26` | `2/0, 26L` | PASS |
| **C_with_kt** | `same-path` | 10174.5 | 10108–10341 | 416.4 | 13094.1 | 26 | `EX=54, UTD=25, FC=26` | `2/0, 26L` | PASS |
| **D_same** | `same-path` | 9035.1 | 9030–9214 | 425.2 | 12851.2 | 0 | `EX=0, UTD=105, FC=0` | `2/0, 26L` | PASS |
| **E_same** | `same-path` | 9119.5 | 9023–9385 | 428.8 | 12692.1 | 0 | `EX=0, UTD=105, FC=0` | `2/0, 26L` | PASS |
| **D_diff** | `diff-path` | 10063.0 | 9864–10094 | 426.1 | 12963.4 | 26 | `EX=54, UTD=25, FC=26` | `2/0, 26L` | PASS |

## 4. Key Takeaways
- **Warm Native HTTP Cache (`B`) vs Cold (`A`):** `10529.0 ms` vs `23563.5 ms` (**+55.3%** faster).
- **Same-Path History + HTTP Cache (`D_same`) vs Warm HTTP Cache (`B`):** `9035.1 ms` vs `10529.0 ms` (**+14.2%** vs `B`, **+61.7%** vs Cold `A`).
- **Different-Path History (`D_diff`) vs Warm HTTP Cache (`B`):** `10063.0 ms` vs `10529.0 ms` (**+4.4%**; path-sensitive history misses and falls back to HTTP cache).
- **Trimmed `OUTPUTS_ONLY` (`C_no_kt`) vs Full `OUTPUTS_ONLY` (`C_with_kt`):** `10298.4 ms` vs `10174.5 ms` (post-edit: `13527.1 ms` vs `13094.1 ms`).
