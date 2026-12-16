# Agent Build Reuse

**Live interactive site & recorded demos:** [`https://cdsap.github.io/agent-build-reuse/`](https://cdsap.github.io/agent-build-reuse/)

Reuse coding-agent **Gradle, Xcode, SwiftPM, and Rust (`cargo`)** build work in CI by capturing validated source state, promoting relevant native Build Cache entries, and (where safe and beneficial) transferring signed project outputs and compatible incremental execution state.

Reference implementation for test-class attestation reuse: [`cdsap/agent-test-reuse`](https://github.com/cdsap/agent-test-reuse).

## Architecture & Repository Layout

The primary product is the **zero-dependency Go CLI and HTTP server in [`cli/`](cli/README.md)**. Both build with Go alone; neither requires Java, Kotlin, Gradle, or the Gradle plugin. The CLI supports Gradle, Xcode, SwiftPM, Rust, and CMake/Ninja checkpoints, including direct `gs://` and `s3://` storage without a server.

The **optional Kotlin settings plugin in `:gradle-integration`** adds Gradle task journaling and a local staging build cache. Apply `io.github.cdsap.agent-build-reuse` in the consuming build's settings before using `-PagentBuildReuse.stagingCache.enabled=true`; the property alone does not install the plugin. Ordinary CLI project-state capture/restore and non-Gradle builds do not need it. The root Gradle build contains the plugin, supporting Kotlin libraries, reference implementations, and their tests; it does not build the Go release binaries.

```text
agent-build-reuse/
  cli/                  # Primary Go module: CLI, HTTP server, storage, signed project-state & test-evidence
  gradle-integration/   # Optional Kotlin Gradle settings plugin: task journal & staging cache
  core/                 # Supporting Kotlin contracts, journal, staging/promotion & reference HTTP server
  project-state/        # Kotlin project-state adapters & quiescence validation; not a Go runtime dependency
  test-evidence/        # Kotlin evidence contracts, context hashing & hardened test selection
  benchmarks/           # Reproducible JVM & Android benchmark fixtures, ProjectGenerator scale runner, HTTP cache fixture & Dockerfiles
  infra/terraform/gcp/  # Dynamic ephemeral GCP stack (GCS bucket + Cloud Run v2 + Secret Manager + Artifact Registry + optional GitHub WIF)
  infra/terraform/aws/  # Optional S3 bucket, lifecycle & GitHub Actions OIDC roles
  .github/actions/     # Go CLI-based publish/restore composite actions
  Formula/             # Homebrew formula pinned to published CLI checksums
  site/                # GitHub Pages source, shot-scraper storyboards & recorded demos
  scripts/             # Deployment, Homebrew formula refresh & site video recording
  docs/                 # ADRs, trust/storage contract, benchmark reports, GCP deployment guide, CI examples & security release gate
```

## Storage & Deployment Model

- **Local agent staging:** `.agent-build-reuse/staging-cache/` (native Gradle entries) and `.agent-build-reuse/store/` (content-addressed SHA-256 ZIP/CAS blobs, manifests, and commit bindings).
- **Remote GCP deployment (Cloud Run + GCS):** [`agent-build-reuse-server`](cli/README.md) runs as a scale-to-zero Cloud Run service backed by an ephemeral GCS bucket (7-day auto-expiry, `force_destroy = true`), serving both scoped checkpoints/CAS (`/v1/repos/...`) and a scoped native Gradle HTTP Build Cache (`/cache/...`) with separate producer-write vs. CI-read-only bearer tokens and HMAC-SHA256 `X-ABR-Signature` verification.
- **Dynamic bring-up & teardown:** Provision and destroy the entire GCP stack with [`scripts/deploy-gcp.sh`](scripts/deploy-gcp.sh) and [`scripts/teardown-gcp.sh`](scripts/teardown-gcp.sh) (details in [`docs/gcp-ephemeral-deployment.md`](docs/gcp-ephemeral-deployment.md)).

## v0.6.0 Benchmark Results ([Complete Benchmark Hub → `docs/benchmarks/README.md`](docs/benchmarks/README.md))

The hub collects all release benchmark reports, including native `sccache`/`ccache` comparisons, Xcode Compilation Cache stacking, signed test-evidence, compression A/B, direct GCS, and archive/CAS session costs. Results retain their original run IDs and versions; they are evidence collected for v0.6.0, not claims that every run used v0.6.0. Same-VM local transport measurements and live WAN measurements are reported separately. Live S3 timing and Windows coverage remain unmeasured.

Measured with [`cdsap/ProjectGenerator`](https://github.com/cdsap/ProjectGenerator) `v0.7.3` on GitHub Actions Linux (`ubuntu-latest`) runners (`--no-daemon --no-configuration-cache`):

| Project | Cold (`A`) | Warm HTTP Cache (`B`) | Same-Path History (`D_same`) | Speedup vs Cold | Speedup vs `B` | Outcomes (`D_same`) |
|---|---:|---:|---:|---:|---:|---|
| **Linux JVM 25-module** (`assemble`, 105 tasks) | 23.6 s | 10.5 s | **9.0 s** | **+61.7%** | **+14.2%** | `0 EX / 105 UTD` |
| **Linux Android 20-module** (`:app:app:assembleDebug`, 402 tasks, AGP 9.5.3 + Compose) | 69.4 s | 30.3 s | **21.1 s** | **+69.6%** | **+30.3%** | **`0 EX / 402 UTD`** |

### Live GCP Cloud Run + GCS + GitHub Actions E2E ([Full Report](docs/benchmarks/live-gcp-github-actions-e2e.md))

Validated end-to-end across ephemeral GCP Cloud Run v2 + GCS stacks (`us-central1`) and GitHub Actions `ubuntu-latest` runners using official `gradle/actions/setup-gradle@v6`, prebuilt [`v0.1.2`](https://github.com/cdsap/agent-build-reuse/releases/tag/v0.1.2) static binaries (zero Go setup on CI consumers), keyless RS256 GitHub OIDC auth, direct GCS V4 Signed URL GET/PUT offload, and HMAC-SHA256 signed manifests:

| Project & Transport | Clean (`setup-gradle`) | Warm GCS `HttpBuildCache` (`setup-gradle`) | ABR Keyless OIDC Restore + Gradle | WAN Capture / Restore | PR Merge +1 Edit (`ANCESTOR_FALLBACK`) | Outcomes (Exact / PR Merge) |
|---|---:|---:|---:|---:|---:|---|
| **`android/nowinandroid`** (`:app:assembleDemoDebug`, 36 Android/Compose/Hilt/KSP/Room/Protobuf modules + `build-logic`, `6,533` files, `205.2 MB → 85.0 MB`, `--bundle-shards 16`) ([Run `49281471544`](https://github.com/cdsap/agent-build-reuse/actions/runs/49281471544) & [Local Cache Run `49445692942`](https://github.com/cdsap/agent-build-reuse/actions/runs/49445692942)) | `150.7 s` (`551 EX`) | `34.4 s` remote / `31.0 s` local (`234 EX / 317 FC`) | **`25.8 s`** (**-82.9%** vs clean, **-25.0%** vs remote / **-16.8%** vs local cache) | **`6.57 s`** capture / **`3.02 s`** restore (`23` artifacts, `71.4 MB` direct GCS) | **`50.6 s`** vs `59.1 s` local cache (**-14.5%**) | **`2 EX / 549 UTD`** (**99.6%**) / `19 EX / 532 UTD` (**96.6%**) |
| **120-module JVM — Sharded Archive** (`122` dirs, `14,757` files, `77.3 MB → 14.5 MB`, `--bundle-shards 16`) ([Run `49187575591`](https://github.com/cdsap/agent-build-reuse/actions/runs/49187575591)) | `67.0 s` | `42.5 s` (`246 EX / 122 FC`) | **`26.0 s`** (**-61.1%** vs clean, **-38.7%** vs HTTP cache) | **`2.69 s`** capture / **`0.92 s`** restore (`23` artifacts) | **`31.0 s`** (**-53.6%** vs clean) | **`0 EX / 489 UTD`** / `10 EX / 479 UTD` |
| **120-module JVM — Batched Gzip CAS** (`14,754` files → `6,868` unique blobs, `28` batch PUTs / `27` batch GETs) ([Run `49188353845`](https://github.com/cdsap/agent-build-reuse/actions/runs/49188353845)) | `77.1 s` | `63.5 s` (`246 EX / 122 FC`) | **`52.3 s`** (**-32.2%** vs clean, **-17.6%** vs HTTP cache) | `10.5 s` 1st / **`0.85 s`** 2nd dedup / **`6.35 s`** restore | **`58.4 s`** (**-24.3%** vs clean) | **`0 EX / 489 UTD`** / `13 EX / 476 UTD` |
| **200-module JVM — Sharded Archive** (`202` dirs, `24,434` files, `128.3 MB → 24.3 MB`, `--bundle-shards 16`) ([Run `49189187193`](https://github.com/cdsap/agent-build-reuse/actions/runs/49189187193)) | `106.6 s` | `109.8 s` (`406 EX / 202 FC`) | **`46.9 s`** (**-56.0%** vs clean, **-57.3%** vs HTTP cache) | **`2.76 s`** capture / **`1.97 s`** restore (`23` artifacts) | **`79.1 s`** (**-25.8%** vs clean) | **`0 EX / 809 UTD`** / `16 EX / 793 UTD` |
| **200-module JVM — Batched Gzip CAS** (`24,434` files → `11,093` unique blobs, `3,229` cross-run dedup) ([Run `49190886797`](https://github.com/cdsap/agent-build-reuse/actions/runs/49190886797)) | `122.8 s` | `97.6 s` (`406 EX / 202 FC`) | **`77.9 s`** (**-36.6%** vs clean, **-20.2%** vs HTTP cache) | `13.5 s` 1st / **`1.73 s`** 2nd dedup / **`10.6 s`** restore | **`76.0 s`** (**-38.1%** vs clean) | **`0 EX / 809 UTD`** / `15 EX / 794 UTD` |

> **Real-world Android & scale takeaways:** On Google's open-source **`android/nowinandroid`** (`:app:assembleDemoDebug`, `551` actionable tasks, native Configuration Cache + Isolated Projects), stacking `agent-build-reuse` on top of `setup-gradle@v6` turns **`549/551` tasks (`99.6%`) `UP-TO-DATE`** (eliminating the `234` non-cacheable Android packaging/DEX/resource tasks that both remote `HttpBuildCache` and `setup-gradle@v6`'s local `~/.gradle/caches/build-cache-1` cache must still re-run). Total CI time drops from **`150.7 s` → `25.8 s`** (**`-82.9%` / `5.8×` vs clean**, **`-25.0%` vs `34.4 s` remote `HttpBuildCache`**, and **`-16.8%` vs `31.0 s` `setup-gradle@v6` local build cache** [`3.22 s` GH Cache restore + `27.8 s` Gradle, `207 MB` in GH Cache vs `84.9 MiB` in GCS]). On the **PR merge + 1 Kotlin edit** workload (`SettingsViewModel.kt`), ABR finishes in **`50.6 s`** (`19 EX / 532 UTD`) vs **`59.1 s`** (`4.11 s` restore + `55.0 s` Gradle, `244 EX / 307 FC`) with `setup-gradle@v6` local build cache (**`-14.5%`**). On synthetic multi-module JVM scale tests, `--bundle-shards 16` restores **120 modules (`14,757` files) in `0.92 s`** (`26.0 s` total, **-61.1% vs clean**) and **200 modules (`24,434` files, `128.3 MB`) in `1.97 s`** (`46.9 s` total, **-56.0% vs clean / -57.3% vs warm HTTP cache**).

### Apple Silicon Xcode & SwiftPM Real-World Benchmarks ([Full Report](docs/benchmarks/xcode-swiftpm-spike.md))

Validated across **12 separate fresh GitHub Actions `macos-latest` (`macos-26-arm64`, `Xcode 26.6 / 17F113`, `Swift 6.3.3`) VMs** ([Run `49696391201`](https://github.com/cdsap/agent-build-reuse/actions/runs/49696391201), `12/12` jobs green) comparing **Clean CI**, **Naive Cache** (raw `.build/` or `DerivedData/` tar restore simulating `actions/cache` *without* Git `mtime` normalization), **ABR Exact Commit**, and **ABR +1 Real Swift Edit**:

| Real-World Project & Build System (`macos-latest`) | Clean CI | Naive Cache (no `mtime` norm) | ABR Exact Commit (`EXACT_COMMIT`) | ABR +1 Swift Edit (`ANCESTOR_FALLBACK`) | Payload (`ABR` Compressed) |
|---|---:|---:|---|---|---|
| **`swiftlang/swift-syntax` (`603.0.0`, SwiftPM)** | `151.8 s` (`237` compiles) | `108.3 s` (**`240` compiles — `0%` saved!**) | **`35.0 s`** (**`-76.9%` / `4.3×`**, **`3 / 237` compiles**) | **`17.5 s`** (**`-88.5%` / `8.7×`**, **`7 / 237` compiles**) | `4,369` files (`292.2 MB → 110.6 MB`) |
| **100-Module Swift Scale App (`1,200` files, SwiftPM)** | `39.9 s` (`569` compiles) | `34.4 s` (**`553 / 569` compiles — `97.2%` recompiled!**) | **`14.5 s`** (**`-63.7%` / `2.8×`**, **`0 / 569` compiles**) | **`11.4 s`** (**`-71.3%` / `3.5×`**, **`2 / 569` compiles**) | `8,373` files (`48.0 MB → 15.8 MB`) |
| **`airbnb/lottie-ios` (`4.6.1`, `Lottie.xcworkspace` iOS Simulator)** | `604` compiles (`112.0 s` prod / `44.8 s` fast VM) | **`604 / 604` compiles (`0%` saved!)** | **`3 / 604` compiles (`99.5%` skipped)** (`59.9 s`, `-46.5%` vs prod) | **`120 / 604` compiles (`80.1%` skipped)** (`42.3 s`) | `4,556` files (`649.3 MB → 327.7 MB`) |
| **`nicklockwood/SwiftFormat` (`0.64.8`, `SwiftFormat.xcodeproj` macOS)** | `206` compiles (`105.5 s` `SwiftCompile` CPU) | **`206 / 206` compiles (`0%` saved!)** | **`2 / 206` compiles (`99.0%` skipped; `SwiftCompile` `0.0 s`!)** | **`7 / 206` compiles (`96.6%` skipped; `SwiftCompile` `4.2 s`)** | `1,082` files (`49.6 MB → 15.5 MB`, `2.5×` smaller than tar) |

> **Controlled same-VM Xcode 26 comparison ([Run `49761615612`](https://github.com/cdsap/agent-build-reuse/actions/runs/49761615612)):** `lottie-ios` takes **34.18 s** with stacked ABR + Compilation Cache (**25.01 s build**) vs **37.27 s** standalone Compilation Cache (**36.26 s build**), with **73.91 s** clean. `SwiftFormat` takes **21.89 s** stacked (**18.29 s build**) vs **20.87 s** standalone (**20.44 s build**): its build phase improves, but the restore cost makes the total slower. Apple signed test-evidence is separately verified with **0 tests executed** after skip export.

### Rust (`cargo` / `target/`) Real-World Benchmarks ([Full Report](docs/benchmarks/rust-cargo-benchmarks.md))

Controlled same-VM comparisons against warm `sccache 0.10.0` (`100%` hits), with local archive restore + build totals ([Run `49785351869`](https://github.com/cdsap/agent-build-reuse/actions/runs/49785351869)). These are local transport timings, not WAN measurements.

| Real-World Rust Project (Same `ubuntu-latest` VM) | Clean CI | Naive Cache | **Warm `sccache 0.10.0` (`100.0%` hits)** | **ABR Exact Commit (`EXACT_COMMIT`)** | **ABR +1 Rust Edit (`ANCESTOR_FALLBACK`)** |
| --- | ---: | ---: | ---: | ---: | ---: |
| **`BurntSushi/ripgrep`** (`14.1.1`, `33` crates) | `7.78 s` | `3.37 s` (`9` crates) | **`2.88 s`** (`32/32` hits, `10` non-cacheable, `32.4 MB` cache) | **`0.97 s`** (`824 ms` + `145 ms`, **`0/33` crates** — **`3.0×` vs `sccache`**, **`8.0×` vs Clean**) | **`2.32 s`** (`3/33` crates — **beats Warm `sccache` even with an edit!**) |
| **`sharkdp/fd`** (`v10.2.0`, `64` crates) | `52.61 s` | `3.00 s` (`1` crate) | **`36.53 s`** (`62/62` hits, `17` non-cacheable, `49.8 MB` cache) | **`3.04 s`** (`1.92 s` + `1.12 s` — **`12.0×` vs `sccache`**, **`17.3×` vs Clean**) | **`2.70 s`** (`1/64` crate — **`13.5×` vs `sccache`!**) |

### CMake & Ninja (C/C++) Real-World Benchmarks ([Full Report](docs/benchmarks/cmake-ninja-benchmarks.md))

Controlled same-VM comparisons against warm `ccache 4.12.3` (`100%` hits), with local archive restore + build totals ([Run `49785359402`](https://github.com/cdsap/agent-build-reuse/actions/runs/49785359402)).

| Real-World C/C++ Project (Same `ubuntu-latest` VM) | Clean CI | Naive Cache | **Warm `ccache 4.12.3` (`100.0%` hits)** | **ABR Exact Commit (`EXACT_COMMIT`)** | **ABR +1 C/C++ Edit (`ANCESTOR_FALLBACK`)** |
| --- | ---: | ---: | ---: | ---: | ---: |
| **`fmtlib/fmt`** (`11.1.4`, `75` actions) | `81.56 s` | `80.45 s` (`0%`) | **`1.16 s`** (`50/50` hits, `6.4 MB` cache) | **`0.22 s`** (`200 ms` + **`16 ms` `ninja`**, `0/75` — **`5.4×` vs `ccache`**, **`377×` vs Clean**) | `4.11 s` (`21/75` actions, `19.8×` vs Clean) |
| **`facebook/zstd`** (`v1.5.7`, `105` actions) | `40.48 s` | `41.20 s` (`0%`) | **`1.57 s`** (`90/90` hits, `3.9 MB` cache) | **`0.28 s`** (`258 ms` + **`24 ms` `ninja`** — **`5.6×` vs `ccache`**, **`143×` vs Clean**) | **`1.29 s`** (`12/105` — **beats Warm `ccache` even with an edit!**) |

- **Rust vs Warm `sccache 0.10.0` (`100%` hit rate, [Run `49785351869`](https://github.com/cdsap/agent-build-reuse/actions/runs/49785351869)):** ABR Exact beat Warm `sccache` by **`3.0×`** on `ripgrep` (`0.97 s` vs `2.88 s`) and **`12.0×`** on `fd` (`3.04 s` vs `36.53 s`).
- **CMake/Ninja vs Warm `ccache 4.12.3` (`100%` hit rate, [Run `49785359402`](https://github.com/cdsap/agent-build-reuse/actions/runs/49785359402)):** ABR Exact beat Warm `ccache` by **`5.4×`** on `fmt` (`0.22 s` vs `1.16 s`) and **`5.6×`** on `zstd` (`0.28 s` vs `1.57 s`).
- **Real-World Ed25519 `test-evidence` & Composite Actions ([Run `49789521165`](https://github.com/cdsap/agent-build-reuse/actions/runs/49789521165)):** Cut `:gradle-integration:test` from **`49.42 s → 13.53 s`** (`3.7×`, `8/8` TestKit suites verified with Ed25519 public key) and verified live `publish-checkpoint` → `restore-checkpoint` with zero CI secrets (`216 ms` restore, `25 ms` `ninja`).

### Compression, Direct Buckets & Session Costs

- **Compression A/B ([Run `49785351869`](https://github.com/cdsap/agent-build-reuse/actions/runs/49785351869)):** On `ripgrep`, `auto` restores **79.3 MB in 0.65 s** versus **261.4 MB in 0.25 s** with `none`; on `fd`, **223.2 MB in 1.55 s** versus **747.2 MB in 0.97 s**. These local CPU savings trade roughly 3.3× the bytes and do not establish a WAN benefit. The [hub](docs/benchmarks/README.md) includes capture timings and `fast` results.
- **Direct GCS WAN:** 25-module SwiftPM, **23.11 s clean → 11.15 s** total (**7.94 s restore + 3.21 s build**), verified with an Ed25519 public key and no checkpoint server. See the [direct-bucket report](docs/serverless-direct-buckets.md).
- **Archive/CAS across ten commits:** The [session report](docs/benchmarks/multi-commit-session-benchmark.md) separates total capture/restore cost, deduplication, and stored bytes; the [path-relocation report](docs/benchmarks/path-relocation-analysis.md) documents compatibility limits across build systems.

## Install & Build

The examples below target v0.6.0 after publication. See the [release guide](docs/releases/v0.6.0.md) for publication status and the Homebrew checksum refresh; use the latest published version until those assets are available.

### Homebrew (macOS & Linux)
```bash
brew tap cdsap/agent-build-reuse https://github.com/cdsap/agent-build-reuse
brew install agent-build-reuse
```

### GitHub Actions Composite Actions (Floating `@v0` Tag + Zero-Secret Ed25519)
```yaml
- uses: cdsap/agent-build-reuse/.github/actions/restore-checkpoint@v0
  with:
    server-url: ${{ vars.ABR_SERVER_URL }} # or gs://bucket/prefix / s3://bucket/prefix
    signing-public-key: ${{ vars.ABR_SIGNING_PUBLIC_KEY }} # fork-safe Ed25519 public key (zero secrets!)
    build-system: gradle # gradle | xcode | swiftpm | rust | ninja
    cli-version: v0.6.0
```

### Coding-Agent MCP Server & Skill
```bash
# Generate asymmetric Ed25519 keypair (private key on producer, public key in CI vars)
agent-build-reuse keygen

# Start pure-Go stdio MCP server for Claude Code, Codex, Cursor, or Antigravity
agent-build-reuse mcp
```
See [`skills/agent-build-reuse/SKILL.md`](skills/agent-build-reuse/SKILL.md) and [`.github/actions/publish-checkpoint/action.yml`](.github/actions/publish-checkpoint/action.yml).

### Build the Native Go Binaries from Source

```bash
cd cli
go build -o ../build/bin/agent-build-reuse ./cmd/agent-build-reuse
go build -o ../build/bin/agent-build-reuse-server ./cmd/agent-build-reuse-server
```

## CLI Quickstart

```bash
# 1. Start a session and run iterative agent builds (staged locally, zero remote cache writes)
agent-build-reuse session start
agent-build-reuse run -- ./gradlew :app:assemble --build-cache -PagentBuildReuse.stagingCache.enabled=true
agent-build-reuse session status

# 2. Auto-discover Gradle modules + history, pack into 16 shards, upload to Cloud Run + GCS, sign & bind HEAD
git commit -m "Implement feature"
agent-build-reuse project-state capture \
  --repo org/repo --profile incremental-experimental --quiesce \
  --auto-discover-gradle --bundle-shards 16 \
  --remote "$ABR_SERVER_URL" --token "$ABR_PRODUCER_TOKEN" --signing-secret "$ABR_SIGNING_SECRET" \
  --publish-checkpoint --bind-commit HEAD

# Optional: install Git hooks (preserves existing hooks & core.hooksPath; best-effort by default)
agent-build-reuse hooks install

# 3. Fresh CI checkout (keyless OIDC or read-only token, PR merge-commit ancestor fallback, fail-open)
agent-build-reuse restore --repo org/repo --commit "$GITHUB_SHA" --fallback-ancestors 5 \
  --remote "$ABR_SERVER_URL" --profile incremental-experimental --allow-experimental-history
./gradlew :app:assemble --build-cache
```

## Documentation

- **[Benchmark Hub & Cross-Ecosystem Comparison (`docs/benchmarks/README.md`)](docs/benchmarks/README.md)**
- [CLI & Cloud Run Server Reference (`cli/`)](cli/README.md)
- [Serverless Direct-Bucket Backends (`gs://` & `s3://`, Zero Cloud Run)](docs/serverless-direct-buckets.md)
- [Ephemeral GCP Deployment Guide (Cloud Run + GCS + Terraform)](docs/gcp-ephemeral-deployment.md)
- [GCP Terraform Module Reference (`infra/terraform/gcp/`)](infra/terraform/gcp/README.md)
- [Sample GitHub Actions GCP Cloud Run Workflow](docs/examples/github-actions-gcp-cloudrun.yml)
- [Sample GitHub Actions Generic Agent-to-CI Workflow](docs/examples/github-actions-agent-to-ci.yml)
- [ADR-0001: Bootstrap & MVP Scope](docs/adr/0001-bootstrap-and-mvp-scope.md)
- [Trust & Storage Contract (v1)](docs/trust-and-storage-contract.md)
- [ABR-02 Incremental Transfer Spike Report](docs/benchmarks/abr-02-incremental-transfer-spike.md)
- [ABR-11 Selective Transfer & CAS Spike Report](docs/benchmarks/abr-11-selective-transfer-spike.md)
- [ABR-13 ProjectGenerator Scale Benchmarks (JVM & Android)](docs/benchmarks/abr-13-projectgenerator-scale-benchmarks.md)
- [Live GCP Cloud Run + GCS + GitHub Actions E2E Report (`android/nowinandroid` & 200-Module Scale)](docs/benchmarks/live-gcp-github-actions-e2e.md)
- [Path-Relocation & Workspace-Path Analysis (Gradle, SwiftPM/Xcode & Rust)](docs/benchmarks/path-relocation-analysis.md)
- [Multi-Commit Coding-Agent Session Benchmark (10 Commits: Archive vs CAS)](docs/benchmarks/multi-commit-session-benchmark.md)
- [Xcode & SwiftPM Real-World Benchmark Report (Apple Silicon `llbuild` GA)](docs/benchmarks/xcode-swiftpm-spike.md)
- [Rust (`cargo` / `target/`) Real-World Benchmark Report (`ripgrep` & `fd`)](docs/benchmarks/rust-cargo-benchmarks.md)
- [CMake & Ninja (C/C++) Real-World Benchmark Report (`fmt` & `zstd`)](docs/benchmarks/cmake-ninja-benchmarks.md)
- [Coding-Agent Skill & MCP Setup (`skills/agent-build-reuse/SKILL.md`)](skills/agent-build-reuse/SKILL.md)
- [v0.6.0 Release Notes & Publication Procedure](docs/releases/v0.6.0.md)
- [Historical MVP Release Gate & Security Checklist](docs/release-gate-and-security.md)

## Development & Validation

```bash
# Test and build the native Go CLI & Cloud Run server
(cd cli && go vet ./... && go test -race ./... && go build ./cmd/agent-build-reuse && go build ./cmd/agent-build-reuse-server)

# Validate Terraform formatting & configuration
(cd infra/terraform/gcp && terraform fmt -check -recursive && terraform init -backend=false && terraform validate)

# Validate the optional Kotlin plugin, supporting modules & Go/Kotlin reference interop
./gradlew check --no-daemon --stacktrace
```
