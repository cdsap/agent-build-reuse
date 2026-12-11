# ABR-13 ProjectGenerator Scale Benchmark (JVM, 25 modules, rhombus)

## 1. Configuration & Environment
- **ProjectGenerator:** `v0.7.3` (`--type jvm --shape rhombus --layers 4 --modules 25 --classes-module 15 --di none`)
- **Gradle:** `9.7.1` (`--no-daemon --no-configuration-cache` on fresh CI consumers)
- **Tasks:** `assemble`
- **Host:** `Darwin / arm64` | **Java:** `openjdk version "25.0.4.1" 2026-08-18 LTS`
- **Measured repetitions:** `3`

## 2. Producer Workflow & Archive Breakdown
- **Producer daemon mode:** `True` (iter1: `14098.8 ms`, iter2 broken: exit `1`, iter3 final: `1724.51 ms`, quiesce `--stop`: `406.79 ms`)
- **Native HTTP cache seed:** `100` PUTs, `985,826` bytes (`22643.89 ms`)

| Archive Profile | Files | Uncompressed | Compressed (`.tar.gz`) | `*/build/kotlin` | `.gradle` History | Pack (ms) |
|---|---:|---:|---:|---:|---:|---:|
| `OUTPUTS_ONLY` (no `build/kotlin`) | 1026 | 3,415,070 B | 1,277,380 B | 0 B | 0 B | 276.38 |
| `OUTPUTS_ONLY` (with `build/kotlin`) | 3502 | 16,615,239 B | 1,793,930 B | 13,200,169 B | 0 B | 529.81 |
| `INCREMENTAL_EXPERIMENTAL` (outputs + history) | 3517 | 17,997,566 B | 2,111,326 B | 13,200,169 B | 1,382,327 B | 543.18 |

- `*/build/kotlin` share of `outputs_and_history`: **73.3%** uncompressed; excluding `*/build/kotlin` from `OUTPUTS_ONLY` shrinks compressed archive size by **28.8%** (`1,793,930 B` → `1,277,380 B`).

## 3. Consumer Benchmark Results (Median of Repetitions)

| Variant | Path Mode | Median Total (ms) | Range (ms) | Restore (ms) | Post-Edit +1 (ms) | HTTP Hits | Outcomes (`EX/UTD/FC`) | Kotlin IC (`inc/non-inc`, lines) | Parity |
|---|---|---:|---:|---:|---:|---:|---|---|---|
| **A** | `same-path` | 14518.1 | 14280–18555 | 0.0 | 14426.0 | 0 | `EX=80, UTD=25, FC=0` | `2/0, 26L` | PASS |
| **B** | `same-path` | 7492.4 | 7363–8388 | 0.0 | 14751.4 | 26 | `EX=54, UTD=25, FC=26` | `2/0, 26L` | PASS |
| **C_no_kt** | `same-path` | 7944.7 | 7733–43549 | 237.1 | 15006.9 | 26 | `EX=54, UTD=25, FC=26` | `2/0, 26L` | PASS |
| **C_with_kt** | `same-path` | 8738.8 | 8666–34731 | 788.4 | 23089.8 | 26 | `EX=54, UTD=25, FC=26` | `2/0, 26L` | PASS |
| **D_same** | `same-path` | 7472.6 | 7323–8266 | 777.0 | 14522.8 | 0 | `EX=0, UTD=105, FC=0` | `2/0, 26L` | PASS |
| **E_same** | `same-path` | 7490.2 | 7088–7694 | 738.0 | 14175.7 | 0 | `EX=0, UTD=105, FC=0` | `2/0, 26L` | PASS |
| **D_diff** | `diff-path` | 8294.7 | 7894–8372 | 755.2 | 14931.9 | 26 | `EX=54, UTD=25, FC=26` | `2/0, 26L` | PASS |

## 4. Key Takeaways
- **Warm Native HTTP Cache (`B`) vs Cold (`A`):** `7492.4 ms` vs `14518.1 ms` (**+48.4%** faster).
- **Same-Path History + HTTP Cache (`D_same`) vs Warm HTTP Cache (`B`):** `7472.6 ms` vs `7492.4 ms` (**+0.3%** vs `B`, **+48.5%** vs Cold `A`).
- **Different-Path History (`D_diff`) vs Warm HTTP Cache (`B`):** `8294.7 ms` vs `7492.4 ms` (**-10.7%**; path-sensitive history misses and falls back to HTTP cache).
- **Trimmed `OUTPUTS_ONLY` (`C_no_kt`) vs Full `OUTPUTS_ONLY` (`C_with_kt`):** `7944.7 ms` vs `8738.8 ms` (post-edit: `15006.9 ms` vs `23089.8 ms`).
