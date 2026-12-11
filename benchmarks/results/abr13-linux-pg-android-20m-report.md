# ABR-13 ProjectGenerator Scale Benchmark (ANDROID, 20 modules, rhombus)

## 1. Configuration & Environment
- **ProjectGenerator:** `v0.7.3` (`--type android --shape rhombus --layers 4 --modules 20 --classes-module 10 --di none`)
- **Gradle:** `9.7.1` (`--no-daemon --no-configuration-cache` on fresh CI consumers)
- **Tasks:** `:app:app:assembleDebug`
- **Host:** `Linux / x86_64` | **Java:** `openjdk version "23.0.2" 2025-01-21`
- **Measured repetitions:** `2`

## 2. Producer Workflow & Archive Breakdown
- **Producer daemon mode:** `True` (iter1: `70721.67 ms`, iter2 broken: exit `1`, iter3 final: `5551.76 ms`, quiesce `--stop`: `928.36 ms`)
- **Native HTTP cache seed:** `795` PUTs, `36,098,818` bytes (`179183.34 ms`)

| Archive Profile | Files | Uncompressed | Compressed (`.tar.gz`) | `*/build/kotlin` | `.gradle` History | Pack (ms) |
|---|---:|---:|---:|---:|---:|---:|
| `OUTPUTS_ONLY` (no `build/kotlin`) | 2919 | 87,887,949 B | 36,075,286 B | 0 B | 0 B | 3053.8 |
| `OUTPUTS_ONLY` (with `build/kotlin`) | 4793 | 99,098,494 B | 36,644,058 B | 11,210,545 B | 0 B | 3294.88 |
| `INCREMENTAL_EXPERIMENTAL` (outputs + history) | 4808 | 102,809,687 B | 37,387,830 B | 11,210,545 B | 3,711,193 B | 3364.69 |

- `*/build/kotlin` share of `outputs_and_history`: **10.9%** uncompressed; excluding `*/build/kotlin` from `OUTPUTS_ONLY` shrinks compressed archive size by **1.6%** (`36,644,058 B` → `36,075,286 B`).

## 3. Consumer Benchmark Results (Median of Repetitions)

| Variant | Path Mode | Median Total (ms) | Range (ms) | Restore (ms) | Post-Edit +1 (ms) | HTTP Hits | Outcomes (`EX/UTD/FC`) | Kotlin IC (`inc/non-inc`, lines) | Parity |
|---|---|---:|---:|---:|---:|---:|---|---|---|
| **A** | `same-path` | 69391.4 | 68967–69816 | 0.0 | 29803.4 | 0 | `EX=348, UTD=54, FC=0` | `2/0, 84L` | PASS |
| **B** | `same-path` | 30290.6 | 30254–30327 | 0.0 | 29378.2 | 227 | `EX=138, UTD=54, FC=210` | `2/0, 84L` | PASS |
| **C_no_kt** | `same-path` | 31512.1 | 31327–31697 | 1143.2 | 29846.6 | 227 | `EX=138, UTD=54, FC=210` | `2/0, 84L` | PASS |
| **C_with_kt** | `same-path` | 32531.7 | 32468–32595 | 1441.4 | 30840.3 | 227 | `EX=138, UTD=54, FC=210` | `2/0, 84L` | PASS |
| **D_same** | `same-path` | 21123.7 | 21072–21176 | 1457.5 | 30177.3 | 0 | `EX=0, UTD=402, FC=0` | `2/0, 84L` | PASS |
| **E_same** | `same-path` | 21331.0 | 21296–21366 | 1465.2 | 30130.3 | 0 | `EX=0, UTD=402, FC=0` | `2/0, 84L` | PASS |
| **D_diff** | `diff-path` | 31579.0 | 31472–31685 | 1457.7 | 30076.1 | 210 | `EX=138, UTD=54, FC=210` | `2/0, 84L` | PASS |

## 4. Key Takeaways
- **Warm Native HTTP Cache (`B`) vs Cold (`A`):** `30290.6 ms` vs `69391.4 ms` (**+56.3%** faster).
- **Same-Path History + HTTP Cache (`D_same`) vs Warm HTTP Cache (`B`):** `21123.7 ms` vs `30290.6 ms` (**+30.3%** vs `B`, **+69.6%** vs Cold `A`).
- **Different-Path History (`D_diff`) vs Warm HTTP Cache (`B`):** `31579.0 ms` vs `30290.6 ms` (**-4.3%**; path-sensitive history misses and falls back to HTTP cache).
- **Trimmed `OUTPUTS_ONLY` (`C_no_kt`) vs Full `OUTPUTS_ONLY` (`C_with_kt`):** `31512.1 ms` vs `32531.7 ms` (post-edit: `29846.6 ms` vs `30840.3 ms`).
