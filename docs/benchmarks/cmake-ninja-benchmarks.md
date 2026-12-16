# CMake & Ninja (C/C++) Real-World Benchmark Report

Tracking issue & PR: [#159](https://github.com/cdsap/agent-build-reuse/issues/159) / [PR #164](https://github.com/cdsap/agent-build-reuse/pull/164) / [PR #165](https://github.com/cdsap/agent-build-reuse/pull/165)
Workflow: [`.github/workflows/cmake-ninja-benchmarks.yml`](../../.github/workflows/cmake-ninja-benchmarks.yml)

---

## Live `ubuntu-latest` Results ([Run `49763276971`](https://github.com/cdsap/agent-build-reuse/actions/runs/49763276971), `2/2` Jobs Green)

- **Runner Environment:** GitHub Actions `ubuntu-latest` (`ubuntu-26.04`), **`CMake 4.5.1`**, **`Ninja 1.13.2`**, **`GCC / c++ 15.2.0`**.
- **Controlled Same-VM Comparison:** Fresh `git clone` per scenario comparing **Clean CI (`cmake -G Ninja && ninja`)**, **Naive Cache (`tar.gz` without Git `mtime` normalization)**, **ABR Exact Commit (`EXACT_COMMIT`, 16 file-level shards)**, and **ABR +1 C/C++ Source Edit (`ANCESTOR_FALLBACK`)**.

| Real-World C/C++ Project (`ubuntu-latest`) | Clean CI (`cmake + ninja`) | Naive Cache (no `mtime` norm) | ABR Exact Commit (`EXACT_COMMIT`) | ABR +1 C/C++ Edit (`ANCESTOR_FALLBACK`) | Captured Payload (`cmake-build/`) |
| --- | ---: | ---: | --- | --- | --- |
| **`fmtlib/fmt`** (`11.1.4`, C++ lib + tests, `75` actions) | **`63.77 s`** (`75` actions) | **`63.02 s`** (`0.13 s` tar + `62.89 s`, **`76` actions — `0%` saved!**) | **`0.18 s`** (`169 ms` restore + **`14 ms` `ninja`**, **`0 / 75` actions**, **`-99.7%` / `348×` vs Clean**, **`344×` vs Naive Cache**) | **`3.29 s`** (`180 ms` restore + `3.11 s` `ninja`, `21 / 75` actions, **`-94.8%` / `19.4×` vs Clean**) | `103` files (`45.6 MB → 15.3 MB`, captured in **`123 ms`**) |
| **`facebook/zstd`** (`v1.5.7`, `libzstd` + `zstd` CLI, `105` actions) | **`47.27 s`** (`105` actions) | **`46.86 s`** (`0.06 s` tar + `46.80 s`, **`106` actions — `0%` saved!**) | **`0.28 s`** (`257 ms` restore + **`27 ms` `ninja`**, `8` symlink checks, **`-99.4%` / `166×` vs Clean**, **`165×` vs Naive Cache**) | **`1.27 s`** (`263 ms` restore + `1.01 s` `ninja`, `12 / 105` actions, **`-97.3%` / `37.2×` vs Clean**) | `135` files (`10.1 MB → 4.4 MB`, captured in **`65 ms`**) |

### Key Takeaways

1. **Why plain `actions/cache` fails Ninja (`0%` saved):** Ninja tracks dependencies in `.ninja_log` and `.ninja_deps` using file `mtime`s. Restoring a build directory onto a fresh `git clone` makes every `.c`/`.cc`/`.h` source file newer than the restored `.o` files, triggering a **100% rebuild** (`76/75` actions on `fmt`, `106/105` actions on `zstd`).
2. **Instant zero-action C++ builds with ABR:** `agent-build-reuse` normalizes Git source `mtime`s (`gitid.NormalizeGitMtimes`) and preserves nanosecond output `mtime`s, `+x` executable bits, and relative shared-library symlinks (`libzstd.so -> libzstd.so.1 -> libzstd.so.1.5.7`), letting Ninja finish in **`14 ms`** (`fmt`, `0` actions) and **`27 ms`** (`zstd`, `zstd --version` verified immediately post-restore).
3. **Strict toolchain safety:** Pins `cmakeVersion`, `ninjaVersion`, `compilerVersion`, `osFamily`, and `osArch` automatically via `agent-build-reuse ninja info`.
