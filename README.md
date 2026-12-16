# Agent Build Reuse

**Live interactive site & recorded demos:** [`https://cdsap.github.io/agent-build-reuse/`](https://cdsap.github.io/agent-build-reuse/)

Reuse coding-agent **Gradle, Xcode, SwiftPM, and Rust (`cargo`)** build work in CI by capturing validated source state, promoting relevant native Build Cache entries, and (where safe and beneficial) transferring signed project outputs and compatible incremental execution state.

Reference implementation for test-class attestation reuse: [`cdsap/agent-test-reuse`](https://github.com/cdsap/agent-test-reuse).

## Architecture & Modules

```text
agent-build-reuse/
  cli/                  # Native Go CLI & GCS-backed Cloud Run HTTP server (zero external Go deps)
  core/                 # Kotlin/JVM versioned contracts, canonical JSON, digests, working-tree identity, journal, staging store, checkpoint promoter & reference HTTP server
  gradle-integration/   # Gradle settings plugin: BuildEventsListenerRegistry task journal, StagingBuildCacheService & version-gated build-op key attribution
  project-state/        # Safe transactional capture & restore adapters (OUTPUTS_ONLY + opt-in INCREMENTAL_EXPERIMENTAL with daemon quiescence guard)
  test-evidence/        # Separate optional adapter for agent-test-reuse (M4)
  benchmarks/           # Reproducible JVM & Android benchmark fixtures, ProjectGenerator scale runner, HTTP cache fixture & Dockerfiles
  infra/terraform/gcp/  # Dynamic ephemeral GCP stack (GCS bucket + Cloud Run v2 + Secret Manager + Artifact Registry + optional GitHub WIF)
  scripts/              # One-command GCP deploy (`deploy-gcp.sh`) & teardown (`teardown-gcp.sh`)
  docs/                 # ADRs, trust/storage contract, benchmark reports, GCP deployment guide, CI examples & security release gate
```

## Storage & Deployment Model

- **Local agent staging:** `.agent-build-reuse/staging-cache/` (native Gradle entries) and `.agent-build-reuse/store/` (content-addressed SHA-256 ZIP/CAS blobs, manifests, and commit bindings).
- **Remote GCP deployment (Cloud Run + GCS):** [`agent-build-reuse-server`](cli/README.md) runs as a scale-to-zero Cloud Run service backed by an ephemeral GCS bucket (7-day auto-expiry, `force_destroy = true`), serving both scoped checkpoints/CAS (`/v1/repos/...`) and a scoped native Gradle HTTP Build Cache (`/cache/...`) with separate producer-write vs. CI-read-only bearer tokens and HMAC-SHA256 `X-ABR-Signature` verification.
- **Dynamic bring-up & teardown:** Provision and destroy the entire GCP stack with [`scripts/deploy-gcp.sh`](scripts/deploy-gcp.sh) and [`scripts/teardown-gcp.sh`](scripts/teardown-gcp.sh) (details in [`docs/gcp-ephemeral-deployment.md`](docs/gcp-ephemeral-deployment.md)).

## Measured Benchmark Highlights ([Complete Benchmark Hub → `docs/benchmarks/README.md`](docs/benchmarks/README.md))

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

> **Controlled same-VM Xcode 26 Stacked Comparison ([Run `49751679630`](https://github.com/cdsap/agent-build-reuse/actions/runs/49751679630)):** With file-level 16-shard parallelism, `flate.BestSpeed`, `SourcePackages/repositories/` pruning (`-28%` compressed payload), and stacked `--include-compilation-cache`, **`airbnb/lottie-ios` iOS Simulator hit `42.33 s` total (`31.67 s` `xcodebuild`, `3/604` compiles) — beating standalone Xcode 26 Compilation Cache (`47.34 s` total, `46.03 s` `xcodebuild`) by `5.0 s` on the exact same `macos-26-arm64` VM**, and cutting `+1 Swift edit` rebuilds by **`-14.0 s`** (`lottie-ios`) and **`-10.9 s`** (`SwiftFormat`, where stacked `xcodebuild` reached **`18.60 s`** vs `18.86 s` standalone Compilation Cache). Apple `test-evidence` (`export-apple-skip-args`) was also verified live on `macos-latest` (`0` executed tests after `--skip`).

### Rust (`cargo` / `target/`) Real-World Benchmarks ([Full Report](docs/benchmarks/rust-cargo-benchmarks.md))

Validated on GitHub Actions `ubuntu-latest` (`rustc 1.100.1`, `cargo 1.100.1`, [Run `49705709208`](https://github.com/cdsap/agent-build-reuse/actions/runs/49705709208), `4/4` jobs green):

| Real-World Rust Project (`ubuntu-latest`) | Clean CI (`cargo build`) | Naive Cache (no `mtime` norm) | ABR Exact Commit (`EXACT_COMMIT`) | ABR +1 Rust Edit (`ANCESTOR_FALLBACK`) | Payload (`target/`) |
|---|---:|---:|---|---|---|
| **`BurntSushi/ripgrep` (`14.1.1`, `33` crates)** | `9.54 s` (`33` crates) | `4.01 s` (`9` workspace crates recompiled) | **`1.70 s`** (**`-82.2%` / `5.6×`**, **`61 ms` `cargo build`**, **`0 / 33` crates**) | **`3.71 s`** (**`-61.2%` / `2.6×`**, `3 / 33` crates) | `348` files (`261.3 MB → 69.5 MB`) |
| **`sharkdp/fd` (`v10.2.0`, `64` crates)** | `52.57 s` (`64` crates) | `3.59 s` (`1` root crate recompiled) | **`4.01 s`** (**`-92.4%` / `13.1×`**, **`79 ms` `cargo build`**, **`0 / 64` crates**) | **`5.23 s`** (**`-90.1%` / `10.1×`**, `1 / 64` crate) | `1,577` files (`746.7 MB → 193.5 MB`) |

### CMake & Ninja (C/C++) Real-World Benchmarks ([Full Report](docs/benchmarks/cmake-ninja-benchmarks.md))

Validated on GitHub Actions `ubuntu-latest` (`CMake 4.5.1`, `Ninja 1.13.2`, `GCC 15.2.0`, [Run `49763276971`](https://github.com/cdsap/agent-build-reuse/actions/runs/49763276971), `2/2` jobs green):

| Real-World C/C++ Project (`ubuntu-latest`) | Clean CI (`cmake + ninja`) | Naive Cache (no `mtime` norm) | ABR Exact Commit (`EXACT_COMMIT`) | ABR +1 C/C++ Edit (`ANCESTOR_FALLBACK`) | Payload (`cmake-build/`) |
|---|---:|---:|---|---|---|
| **`fmtlib/fmt` (`11.1.4`, C++ lib + tests, `75` actions)** | `63.77 s` (`75` actions) | `63.02 s` (**`76` actions — `0%` saved!**) | **`0.18 s`** (**`-99.7%` / `348×`**, **`14 ms` `ninja`**, **`0 / 75` actions**) | **`3.29 s`** (**`-94.8%` / `19.4×`**, `21 / 75` actions) | `103` files (`45.6 MB → 15.3 MB`) |
| **`facebook/zstd` (`v1.5.7`, `libzstd` + `zstd` CLI, `105` actions)** | `47.27 s` (`105` actions) | `46.86 s` (**`106` actions — `0%` saved!**) | **`0.28 s`** (**`-99.4%` / `166×`**, **`27 ms` `ninja`**, `zstd --version` ✅) | **`1.27 s`** (**`-97.3%` / `37.2×`**, `12 / 105` actions) | `135` files (`10.1 MB → 4.4 MB`) |

- **Rust vs Warm `sccache 0.10.0` (`100%` hit rate, [Run `49785351869`](https://github.com/cdsap/agent-build-reuse/actions/runs/49785351869)):** ABR Exact beat Warm `sccache` by **`3.0×`** on `ripgrep` (`0.97 s` vs `2.88 s`) and **`12.0×`** on `fd` (`3.04 s` vs `36.53 s`).
- **CMake/Ninja vs Warm `ccache 4.12.3` (`100%` hit rate, [Run `49785359402`](https://github.com/cdsap/agent-build-reuse/actions/runs/49785359402)):** ABR Exact beat Warm `ccache` by **`5.4×`** on `fmt` (`0.22 s` vs `1.16 s`) and **`5.6×`** on `zstd` (`0.28 s` vs `1.57 s`).
- **Real-World Ed25519 `test-evidence` & Composite Actions ([Run `49789521165`](https://github.com/cdsap/agent-build-reuse/actions/runs/49789521165)):** Cut `:gradle-integration:test` from **`49.42 s → 13.53 s`** (`3.7×`, `8/8` TestKit suites verified with Ed25519 public key) and verified live `publish-checkpoint` → `restore-checkpoint` with zero CI secrets (`216 ms` restore, `25 ms` `ninja`).

## Install & Build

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
    cli-version: v0.5.0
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
- [Release Gate & Security Checklist](docs/release-gate-and-security.md)

## Development & Validation

```bash
# Test and build the native Go CLI & Cloud Run server
(cd cli && go vet ./... && go test -race ./... && go build ./cmd/agent-build-reuse && go build ./cmd/agent-build-reuse-server)

# Validate Terraform formatting & configuration
(cd infra/terraform/gcp && terraform fmt -check -recursive && terraform init -backend=false && terraform validate)

# Validate all Kotlin/Gradle modules and Go-CLI-to-Kotlin-server interop
./gradlew check --no-daemon --stacktrace
```
