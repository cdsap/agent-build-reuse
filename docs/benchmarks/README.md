# `agent-build-reuse` v0.6.0 Benchmark Hub

This page is the master index of all live, reproducible benchmarks for **`agent-build-reuse`** across **Gradle/Android**, **JVM multi-module scale**, **Xcode & SwiftPM (Apple Silicon)**, **Rust (`cargo`)**, **CMake & Ninja (C/C++)**, **Signed Test-Evidence**, **Archive Compression Modes**, and **Cloud / Serverless Transports**.

Every number below comes from real GitHub Actions runs (`ubuntu-latest` / `macos-latest`) or live Google Cloud Storage (`us-central1`) WAN runs, with direct links to the exact workflow file and run ID.

This is the evidence set collected for [v0.6.0](../releases/v0.6.0.md). Run IDs and the CLI versions recorded in each report remain historical facts; these measurements were not all rerun with the release tag. The [README](../../README.md) summarizes the results and the [interactive site](https://cdsap.github.io/agent-build-reuse/#benchmarks) presents the comparisons. Same-VM archive timings must not be read as WAN timings, and build-only timings exclude checkpoint restore unless explicitly stated.

---

## 1. Cross-Ecosystem Executive Summary

| Ecosystem & Real-World Project | Clean CI | Best Native Cache / Wrapper | **ABR Exact Commit (`EXACT_COMMIT`)** | **ABR +1 File Edit (`ANCESTOR_FALLBACK`)** | Speedup vs Clean / Native | Verified Run |
| --- | ---: | ---: | --- | --- | --- | --- |
| **Android / Gradle** · `android/nowinandroid` (`551` tasks, Cloud Run + GCS WAN) | `150.7 s` | `31.0 s` (`setup-gradle` local) · `34.4 s` (Warm GCS HttpCache) | **`25.8 s`** (`3.02 s` WAN restore + `22.8 s`, **`549/551` UTD — `99.6%`**) | **`50.6 s`** (`532/551` UTD vs `59.1 s` local cache, PR merge `HEAD^2`) | **`5.8×` vs Clean · `1.33×` vs HTTP Cache · `1.20×` vs Local Cache** | [Run `49281471544`](https://github.com/cdsap/agent-build-reuse/actions/runs/49281471544) / [Run `49445692942`](https://github.com/cdsap/agent-build-reuse/actions/runs/49445692942) |
| **JVM Scale** · 200-Module ProjectGenerator (`809` tasks, Cloud Run + GCS WAN) | `106.6 s` | `109.8 s` (Warm GCS HttpCache) | **`46.9 s`** (`1.97 s` WAN restore + `44.9 s`, **`809/809` UTD — `100%`**) | **`79.1 s`** (`793/809` UTD, PR merge) | **`2.3×` vs Clean · `2.34×` vs HTTP Cache** | [Run `49189187193`](https://github.com/cdsap/agent-build-reuse/actions/runs/49189187193) |
| **JVM Scale** · 120-Module ProjectGenerator (`489` tasks, Cloud Run + GCS WAN) | `67.0 s` | `42.5 s` (Warm GCS HttpCache) | **`26.0 s`** (`0.92 s` WAN restore + `25.1 s`, **`489/489` UTD — `100%`**) | **`31.0 s`** (`479/489` UTD, PR merge) | **`2.6×` vs Clean · `1.63×` vs HTTP Cache** | [Run `49187575591`](https://github.com/cdsap/agent-build-reuse/actions/runs/49187575591) |
| **SwiftPM (`macos-latest`)** · `swiftlang/swift-syntax` (`603.0.0`, `237` compiles) | `151.8 s` | `108.3 s` (Naive Cache: `240` compiles, **`0%` saved**) | **`35.0 s`** (`3/237` compiles — `98.7%` skipped) | **`17.5 s`** (`7/237` compiles — `97.0%` skipped) | **`4.3×` exact / `8.7×` +1 edit** | [Run `49696391201`](https://github.com/cdsap/agent-build-reuse/actions/runs/49696391201) |
| **SwiftPM Scale (`macos-latest`)** · 100-Module Swift App (`1,200` files, `569` compiles) | `39.9 s` | `34.4 s` (Naive Cache: `553/569` recompiled) | **`14.5 s`** (**`0/569` compiles — `100%` skipped**) | **`11.4 s`** (`2/569` compiles) | **`2.8×` exact / `3.5×` +1 edit** | [Run `49696391201`](https://github.com/cdsap/agent-build-reuse/actions/runs/49696391201) |
| **Xcode iOS Sim (Same-VM `macos-26-arm64`)** · `airbnb/lottie-ios` (`4.6.1`, `604` compiles) | `73.91 s` | `37.27 s` (Xcode 26 Compilation Cache, `36.26 s` build) | **`34.18 s`** (Stacked `--include-compilation-cache`, **`25.01 s` build**, `3/604`) | **`39.35 s`** (`7.21 s` res + `32.14 s`, `120/604`) | **`2.16×` vs Clean · Beats Xcode 26 Cache (`-3.1 s` total, `-11.3 s` build)** | [Run `49761615612`](https://github.com/cdsap/agent-build-reuse/actions/runs/49761615612) |
| **Xcode macOS (Same-VM `macos-26-arm64`)** · `nicklockwood/SwiftFormat` (`0.64.8`, `206` compiles) | `57.45 s` | `20.87 s` (Xcode 26 Compilation Cache, `20.44 s` build) | **`21.89 s`** (Stacked, **`18.29 s` build** — fastest build, `2/206`) | **`26.82 s`** (`7/206` compiles) | **`2.62×` vs Clean · `-2.15 s` build vs Xcode 26 Cache** | [Run `49761615612`](https://github.com/cdsap/agent-build-reuse/actions/runs/49761615612) |
| **Rust (`ubuntu-latest`, Same VM)** · `BurntSushi/ripgrep` (`14.1.1`, `33` crates) | `7.78 s` | **`2.88 s`** (Warm `sccache 0.10.0`, **`100.0%` hits**) · `3.37 s` (Naive) | **`0.97 s`** (`824 ms` + `145 ms`, **`0/33` crates**) | **`2.32 s`** (`3/33` crates — beats Warm `sccache`!) | **`8.0×` vs Clean · `3.0×` vs Warm `sccache`** | [Run `49785351869`](https://github.com/cdsap/agent-build-reuse/actions/runs/49785351869) |
| **Rust (`ubuntu-latest`, Same VM)** · `sharkdp/fd` (`v10.2.0`, `64` crates) | `52.61 s` | **`36.53 s`** (Warm `sccache 0.10.0`, **`100.0%` hits**, `17` non-cacheable) | **`3.04 s`** (`1.92 s` + `1.12 s` — `79 ms` build in Run `49705709208`) | **`2.70 s`** (`1/64` crate) | **`17.3×` vs Clean · `12.0×` vs Warm `sccache`** | [Run `49785351869`](https://github.com/cdsap/agent-build-reuse/actions/runs/49785351869) |
| **CMake/Ninja (`ubuntu-latest`, Same VM)** · `fmtlib/fmt` (`11.1.4`, `75` actions) | `81.56 s` | **`1.16 s`** (Warm `ccache 4.12.3`, **`100.0%` hits**) · `80.45 s` (Naive, **`0%`**) | **`0.22 s`** (`200 ms` + **`16 ms` `ninja`**, **`0/75` actions**) | **`4.11 s`** (`21/75` actions) | **`377×` vs Clean · `5.4×` vs Warm `ccache`** | [Run `49785359402`](https://github.com/cdsap/agent-build-reuse/actions/runs/49785359402) |
| **CMake/Ninja (`ubuntu-latest`, Same VM)** · `facebook/zstd` (`v1.5.7`, `105` actions) | `40.48 s` | **`1.57 s`** (Warm `ccache 4.12.3`, **`100.0%` hits**) · `41.20 s` (Naive, **`0%`**) | **`0.28 s`** (`258 ms` + **`24 ms` `ninja`**, `zstd --version` ✅) | **`1.29 s`** (`12/105` — beats Warm `ccache`!) | **`143×` vs Clean · `5.6×` vs Warm `ccache`** | [Run `49785359402`](https://github.com/cdsap/agent-build-reuse/actions/runs/49785359402) |

---

## 2. Signed Test-Evidence, Compression A/B & Zero-Secret Ed25519 Actions

### 2.1 Real-World Ed25519-Signed `test-evidence` Timing

| Ecosystem & Target | Full Test Run | ABR + Ed25519 `test-evidence` Export + Skip | Speedup | Verification |
| --- | ---: | ---: | ---: | --- |
| **Gradle (`:gradle-integration:test`)** — 8 real TestKit integration suites ([Run `49789521165`](https://github.com/cdsap/agent-build-reuse/actions/runs/49789521165)) | **`49.42 s`** | **`13.53 s`** (`65 ms` verify/export + `13.46 s` Gradle, `8/8` suites skipped, `disableTaskCachePush=true`) | **`3.7×` (`-72.6%`, `-35.9 s`)** | Zero-secret `ed25519-pub:` verification |
| **SwiftPM (`macos-latest`)** — `swift test --parallel --xunit-output` ([Run `49709689547`](https://github.com/cdsap/agent-build-reuse/actions/runs/49709689547)) | `3/3` suites executed | **`0` tests executed** after `export-apple-skip-args --format swift-test` | `100%` test skip | Signed manifest verified |

### 2.2 Archive Compression A/B (`--compression auto|fast|none`, 16 Parallel File-Level Shards)

Measured on `ubuntu-latest` ([Run `49785351869`](https://github.com/cdsap/agent-build-reuse/actions/runs/49785351869)) on real Cargo `target/` trees:

| Project & Uncompressed Size | Mode | Archive Size | Ratio | Capture Time | Restore Time | Best For |
| --- | --- | ---: | ---: | ---: | ---: | --- |
| **`BurntSushi/ripgrep`** (`261.3 MB`) | `auto` (default) | **`79.3 MB`** | `3.30×` | `0.91 s` | `0.65 s` | Remote WAN (`gs://`, `s3://`, Cloud Run) |
| `BurntSushi/ripgrep` (`261.3 MB`) | `fast` | `79.3 MB` | `3.30×` | `0.98 s` | `0.63 s` | Uniform `flate.BestSpeed` |
| `BurntSushi/ripgrep` (`261.3 MB`) | `none` (`zip.Store`) | `261.4 MB` | `1.00×` | **`0.41 s`** (`2.2×`) | **`0.25 s`** (`2.6×`) | Local disk / fast same-VPC storage |
| **`sharkdp/fd`** (`746.7 MB`) | `auto` (default) | **`223.2 MB`** | `3.35×` | `2.22 s` | `1.55 s` | Remote WAN (`gs://`, `s3://`, Cloud Run) |
| `sharkdp/fd` (`746.7 MB`) | `fast` | `223.2 MB` | `3.35×` | `2.26 s` | `1.54 s` | Uniform `flate.BestSpeed` |
| `sharkdp/fd` (`746.7 MB`) | `none` (`zip.Store`) | `747.2 MB` | `1.00×` | **`1.30 s`** (`1.7×`) | **`0.97 s`** (`1.6×`) | Local disk / fast same-VPC storage |

> **Note:** On repos containing pre-compressed `.jar`/`.apk`/`.aar`/`.png`/`.car` files (Android/JVM/iOS apps), `auto` additionally skips Deflate on those entries automatically while compressing `.o`/`.swiftmodule`/`.class`/metadata with `flate.BestSpeed`.

### 2.3 Serverless Direct `gs://` WAN & Zero-Secret Ed25519 Composite Actions E2E

- **Serverless Direct `gs://` + Ed25519 WAN E2E (zero Cloud Run server):** Ephemeral `us-central1` GCS bucket, 25-module SwiftPM (`301` files, `26.1 MB → 9.66 MB`, 16 shards): `23.11 s` Clean → **`11.15 s` total** (`7.94 s` WAN restore + **`3.21 s`** `swift build`), verified using **only `ed25519-pub:`**; wrong public key cleanly failed closed (`restored=false`). Full details in [serverless-direct-buckets.md](../serverless-direct-buckets.md).
- **Live Zero-Secret Ed25519 Composite Actions E2E ([Run `49789521165`](https://github.com/cdsap/agent-build-reuse/actions/runs/49789521165)):** Zero-trust `agent-build-reuse-server` configured with **only `ABR_SIGNING_PUBLIC_KEY`** (cannot forge checkpoints) → `.github/actions/publish-checkpoint` (`signing-private-key`, `73 ms` capture of `zstd` 16 shards) → wipe outputs → `.github/actions/restore-checkpoint` (`signing-public-key` only, zero CI secrets!) restored in **`216 ms`** (`EXACT_COMMIT`, `RESTORED_OK`), followed by **`25 ms`** `ninja` and `zstd --version` ✅.

---

## 3. Detailed Benchmark Reports Directory

| Report | Scope | Workflow |
| --- | --- | --- |
| [Live GCP Cloud Run + GCS + GitHub Actions E2E](live-gcp-github-actions-e2e.md) | `android/nowinandroid`, 200-module & 120-module JVM, `setup-gradle` local cache vs HTTP cache vs ABR, Round 2 → Round 5 CAS/Sharded scale evolution | [gcp-e2e-nowinandroid.yml](../../.github/workflows/gcp-e2e-nowinandroid.yml), [ci-setup-gradle-local-cache.yml](../../.github/workflows/ci-setup-gradle-local-cache.yml) |
| [Gradle 9.7.1 Internal Operation & JFR Profiling](gradle-971-internal-profiling.md) | Same-VM `BuildOperationListener` + 2 ms JFR decomposition of snapshotting, local cache `tar.gz` unpacking, `executionHistory.bin` / `fileHashes.bin` B-tree I/O, and non-cacheable Android tasks on `android/nowinandroid` | [profile-nowinandroid-gradle-internals.yml](../../.github/workflows/profile-nowinandroid-gradle-internals.yml) |
| [Xcode & SwiftPM Real-World Report](xcode-swiftpm-spike.md) | `swift-syntax`, 100-module Swift, `airbnb/lottie-ios` iOS Sim, `SwiftFormat`, same-VM Xcode 26 Compilation Cache & Stacked `--include-compilation-cache` | [xcode-realworld-benchmarks.yml](../../.github/workflows/xcode-realworld-benchmarks.yml), [xcode-samevm-ios-benchmark.yml](../../.github/workflows/xcode-samevm-ios-benchmark.yml) |
| [Rust Cargo Real-World Report](rust-cargo-benchmarks.md) | `BurntSushi/ripgrep` & `sharkdp/fd` vs Naive Cache & Warm `sccache 0.10.0` (`100%` hit rate) + `--compression` A/B | [rust-cargo-benchmarks.yml](../../.github/workflows/rust-cargo-benchmarks.yml) |
| [CMake & Ninja (C/C++) Real-World Report](cmake-ninja-benchmarks.md) | `fmtlib/fmt` & `facebook/zstd` vs Naive Cache & Warm `ccache 4.12.3` (`100%` hit rate) | [cmake-ninja-benchmarks.yml](../../.github/workflows/cmake-ninja-benchmarks.yml) |
| [Multi-Commit Coding-Agent Session](multi-commit-session-benchmark.md) | 10-commit coding-agent session comparing Archive vs CAS blob deduplication | `cli/benchmarks/multi-commit-session/` |
| [Path-Relocation Analysis](path-relocation-analysis.md) | Empirical path-relocation findings across Gradle, SwiftPM/Xcode (`-debug-prefix-map` / `build.db`), and Rust | [xcode-samevm-ios-benchmark.yml](../../.github/workflows/xcode-samevm-ios-benchmark.yml) |
| [ABR-13 ProjectGenerator Scale Benchmarks](abr-13-projectgenerator-scale-benchmarks.md) | Controlled JVM & Android ProjectGenerator scale curves | [abr02-benchmark.yml](../../.github/workflows/abr02-benchmark.yml) |
| [ABR-11 Selective Transfer & CAS Spike](abr-11-selective-transfer-spike.md) | Selective prefix restore & CAS chunking analysis | — |
| [ABR-02 Incremental Transfer Spike](abr-02-incremental-transfer-spike.md) | Initial feasibility & transfer baseline | [abr02-benchmark.yml](../../.github/workflows/abr02-benchmark.yml) |

---

## 4. Methodology & Known Coverage Boundaries

- **Same-VM control for noisy runners:** All comparative tables for Xcode (`macos-26-arm64`), Rust (`ubuntu-latest`), and CMake/Ninja (`ubuntu-latest`) execute every scenario sequentially on the **same VM** from a fresh `git clone` to eliminate cloud hypervisor CPU variance.
- **Honest remaining gaps:**
  - **Live AWS `s3://` WAN benchmark:** The pure-Go AWS SigV4 `s3://` backend is verified by unit and mock-S3 integration tests (same `ObjectStoreCheckpointStore` codepath verified live on `gs://`), but has not yet been timed against a live AWS S3 bucket.
  - **Windows runners (`windows-latest`):** Current prebuilt releases and benchmarks target `linux` (`amd64`/`arm64`) and `darwin` (`amd64`/`arm64`).
