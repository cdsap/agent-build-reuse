# Rust (`cargo` / `target/`) Real-World Benchmark Report

Tracking issue & PR: [#141](https://github.com/cdsap/agent-build-reuse/issues/141), [PR #146](https://github.com/cdsap/agent-build-reuse/pull/146).

## 1. Live GitHub Actions `ubuntu-latest` Benchmarks (`4/4` Jobs Green)

Measured end-to-end on GitHub Actions `ubuntu-latest` (`x86_64`, **`rustc 1.100.1`**, **`cargo 1.100.1`**) in [`.github/workflows/rust-cargo-benchmarks.yml`](../../.github/workflows/rust-cargo-benchmarks.yml) — **[Run `49705709208`](https://github.com/cdsap/agent-build-reuse/actions/runs/49705709208) (`4/4` jobs green)**:

All consumer scenarios ran sequentially on the **exact same `ubuntu-latest` consumer VM** with a fresh `git clone` and pre-warmed `CARGO_HOME` (`--locked --offline`), isolating compilation and cache-restore performance from crates.io network variance:

| Real-World Rust Project (`ubuntu-latest`) | Clean CI (`cargo build`) | Naive Cache (`tar.gz`, no Git `mtime` norm) | ABR Exact Commit (`EXACT_COMMIT`, `--normalize-git-mtimes`) | ABR +1 Real Rust Edit (`ANCESTOR_FALLBACK`) | Captured Payload (`target/`) |
| --- | ---: | ---: | ---: | ---: | --- |
| **`BurntSushi/ripgrep`** (`14.1.1`, multi-crate workspace, `33` crates) | **`9.54 s`** (`33` crates) | `4.01 s` (`0.78 s` tar + `3.23 s` build, **`9` workspace crates recompiled**) | **`1.70 s`** (`1.63 s` restore + **`61 ms` `cargo build`!**, **`0 / 33` crates**, **`-82.2%` / `5.6×` vs Clean**, **`-57.7%` / `2.4×` vs Naive**) | **`3.71 s`** (`1.57 s` restore + `2.13 s` build, **`3 / 33` crates**, **`-61.2%` / `2.6×` vs Clean**) | `348` files (`261.3 MB → 69.5 MB`) |
| **`sharkdp/fd`** (`v10.2.0`, `64` crates incl. proc-macros) | **`52.57 s`** (`64` crates) | `3.59 s` (`2.14 s` tar + `1.46 s` build, **`1` root crate recompiled**) | **`4.01 s`** (`3.93 s` restore + **`79 ms` `cargo build`!**, **`0 / 64` crates**, **`-92.4%` / `13.1×` vs Clean**) | **`5.23 s`** (`3.86 s` restore + `1.37 s` build, **`1 / 64` crate**, **`-90.1%` / `10.1×` vs Clean**) | `1,577` files (`746.7 MB → 193.5 MB`) |

- **Restored binary integrity verified:** Both `./target/debug/rg --version` (`ripgrep 14.1.1 (rev 4649aa9700)`) and `./target/debug/fd --version` (`fd 10.2.0`) preserved `+x` executable permissions and executed cleanly immediately after restore.

## 1.2 Controlled Same-VM Comparison vs Warm `sccache 0.10.0` ([Run `49785351869`](https://github.com/cdsap/agent-build-reuse/actions/runs/49785351869), `4/4` Jobs Green)

To measure `agent-build-reuse` directly against Rust's most widely used compiler cache, we added **Warm `sccache 0.10.0`** (`CARGO_INCREMENTAL=0`, local disk `SCCACHE_DIR`, **`100.00%` cache hit rate**) on the exact same `ubuntu-latest` consumer VM:

| Real-World Rust Project (Same `ubuntu-latest` VM) | Clean CI | Naive Cache | **Warm `sccache 0.10.0` (`100.0%` hits)** | **ABR Exact Commit (`EXACT_COMMIT`)** | **ABR +1 Rust Edit (`ANCESTOR_FALLBACK`)** |
| --- | ---: | ---: | ---: | ---: | ---: |
| **`BurntSushi/ripgrep`** (`14.1.1`, `33` crates) | `7.78 s` | `3.37 s` (`9` crates) | **`2.88 s`** (`32/32` hits, `10` non-cacheable, `32.4 MB` cache) | **`0.97 s`** (`824 ms` + `145 ms`, **`0/33` crates** — **`3.0×` vs `sccache`**, **`8.0×` vs Clean**) | **`2.32 s`** (`3/33` crates — **beats Warm `sccache` even with an edit!**) |
| **`sharkdp/fd`** (`v10.2.0`, `64` crates) | `52.61 s` | `3.00 s` (`1` crate) | **`36.53 s`** (`62/62` hits, `17` non-cacheable, `49.8 MB` cache) | **`3.04 s`** (`1.92 s` + `1.12 s` — **`12.0×` vs `sccache`**, **`17.3×` vs Clean**) | **`2.70 s`** (`1/64` crate — **`13.5×` vs `sccache`!**) |

> **Why ABR beats `100%`-hit-rate `sccache` by `3.0×–12.0×`:** Even with `0` cache misses, `sccache` cannot cache `build.rs` scripts, proc-macro expansions, Cargo dependency-graph/linking passes (`10` non-cacheable calls on `ripgrep`, `17` on `fd`), or the final linked binary — and forces `CARGO_INCREMENTAL=0`. ABR restores the entire already-linked `target/` workspace directly.

## 1.3 Compression Mode A/B (`--compression auto|fast|none`, [Run `49785351869`](https://github.com/cdsap/agent-build-reuse/actions/runs/49785351869))

| Project (`target/` Uncompressed) | Mode | Archive Size | Capture Time | Restore Time |
| --- | --- | ---: | ---: | ---: |
| **`BurntSushi/ripgrep`** (`261.3 MB`) | `auto` / `fast` | **`79.3 MB`** (`3.3×`) | `0.91 s` / `0.98 s` | `0.65 s` / `0.63 s` |
| `BurntSushi/ripgrep` (`261.3 MB`) | `none` (`zip.Store`) | `261.4 MB` (`1.0×`) | **`0.41 s`** (`2.2×` faster) | **`0.25 s`** (`2.6×` faster) |
| **`sharkdp/fd`** (`746.7 MB`) | `auto` / `fast` | **`223.2 MB`** (`3.3×`) | `2.22 s` / `2.26 s` | `1.55 s` / `1.54 s` |
| `sharkdp/fd` (`746.7 MB`) | `none` (`zip.Store`) | `747.2 MB` (`1.0×`) | **`1.30 s`** (`1.7×` faster) | **`0.97 s`** (`1.6×` faster) |

---

## 2. Why `agent-build-reuse` Fits Rust / Cargo Coding Agents

1. **Zero recompilation on exact commits (`61 ms`–`79 ms` `cargo build`):**
   - Cargo's `.fingerprint/` checks `(mtime, size)` of workspace source files (`src/**/*.rs`, `Cargo.toml`, `Cargo.lock`) as well as proc-macro and `build.rs` outputs.
   - On multi-crate workspaces like `BurntSushi/ripgrep`, plain `actions/cache` / `tar` restore without Git `mtime` normalization triggers recompilation of **all 9 workspace crates (`3.23 s`)** because `git clone` stamps fresh timestamps on every `.rs` file.
   - Normalizing tracked Git source `mtime`s (`agent-build-reuse rust normalize-mtimes` / `--normalize-git-mtimes`) before producer build and before CI restore, combined with automatic nanosecond output `mtime` and `+x` preservation, yields **`0 / 33` (`61 ms`)** on `ripgrep` and **`0 / 64` (`79 ms`)** on `fd`.
2. **Covers what `sccache` cannot:**
   - Unlike compiler-wrapper caches (`sccache`), transferring `target/` directly preserves `build.rs` build-script outputs, proc-macro `.so`/`.dylib` artifacts, incremental compilation caches, and the final linked binary.
3. **Strict toolchain & policy safety:**
   - Pins `rustcVersion`, `cargoVersion`, `rustTarget`, OS, and CPU architecture (`INCOMPATIBLE_RUST_VERSION` / `INCOMPATIBLE_CARGO_VERSION` / `INCOMPATIBLE_RUST_TARGET`).
   - Excludes `.cargo-lock` and exempts `target/` output subdirectories (e.g. `target/debug/build/<crate>/out/src`) from source-collision checks while strictly blocking `.git`, top-level `src/`, and secrets.
