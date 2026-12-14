# Agent Build Reuse

Reuse coding-agent Gradle build work in CI by capturing validated source state, promoting relevant native Gradle Build Cache entries, and (where safe and beneficial) transferring project outputs and compatible incremental execution state.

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

## Measured Benchmark Highlights ([ABR-13](docs/benchmarks/abr-13-projectgenerator-scale-benchmarks.md))

Measured with [`cdsap/ProjectGenerator`](https://github.com/cdsap/ProjectGenerator) `v0.7.3` on GitHub Actions Linux (`ubuntu-latest`) runners (`--no-daemon --no-configuration-cache`):

| Project | Cold (`A`) | Warm HTTP Cache (`B`) | Same-Path History (`D_same`) | Speedup vs Cold | Speedup vs `B` | Outcomes (`D_same`) |
|---|---:|---:|---:|---:|---:|---|
| **Linux JVM 25-module** (`assemble`, 105 tasks) | 23.6 s | 10.5 s | **9.0 s** | **+61.7%** | **+14.2%** | `0 EX / 105 UTD` |
| **Linux Android 20-module** (`:app:app:assembleDebug`, 402 tasks, AGP 9.5.3 + Compose) | 69.4 s | 30.3 s | **21.1 s** | **+69.6%** | **+30.3%** | **`0 EX / 402 UTD`** |

### Live GCP Cloud Run + GCS + GitHub Actions E2E ([Full Report](docs/benchmarks/live-gcp-github-actions-e2e.md))

Validated end-to-end across ephemeral GCP Cloud Run v2 + GCS stacks (`us-central1`) and GitHub Actions `ubuntu-latest` runners using official `gradle/actions/setup-gradle@v6`, prebuilt [`v0.1.0`](https://github.com/cdsap/agent-build-reuse/releases/tag/v0.1.0) static binaries (zero Go setup on CI consumers), keyless RS256 GitHub OIDC auth, and HMAC-SHA256 signed manifests:

| Project & Transport | Clean (`setup-gradle`) | Warm GCS `HttpBuildCache` (`setup-gradle`) | ABR Keyless OIDC Restore + Gradle | WAN Capture / Restore | PR Merge +1 Edit (`ANCESTOR_FALLBACK`) | Outcomes (Exact / PR Merge) |
|---|---:|---:|---:|---:|---:|---|
| **120-module JVM — Sharded Archive** (`122` dirs, `14,757` files, `77.3 MB → 14.5 MB`, `--bundle-shards 16`) ([Run `49187575591`](https://github.com/cdsap/agent-build-reuse/actions/runs/49187575591)) | `67.0 s` | `42.5 s` (`246 EX / 122 FC`) | **`26.0 s`** (**-61.1%** vs clean, **-38.7%** vs HTTP cache) | **`2.69 s`** capture / **`0.92 s`** restore (`23` artifacts) | **`31.0 s`** (**-53.6%** vs clean) | **`0 EX / 489 UTD`** / `10 EX / 479 UTD` |
| **120-module JVM — Batched Gzip CAS** (`14,754` files → `6,868` unique blobs, `28` batch PUTs / `27` batch GETs) ([Run `49188353845`](https://github.com/cdsap/agent-build-reuse/actions/runs/49188353845)) | `77.1 s` | `63.5 s` (`246 EX / 122 FC`) | **`52.3 s`** (**-32.2%** vs clean, **-17.6%** vs HTTP cache) | `10.5 s` 1st / **`0.85 s`** 2nd dedup / **`6.35 s`** restore | **`58.4 s`** (**-24.3%** vs clean) | **`0 EX / 489 UTD`** / `13 EX / 476 UTD` |
| **200-module JVM — Sharded Archive** (`202` dirs, `24,434` files, `128.3 MB → 24.3 MB`, `--bundle-shards 16`) ([Run `49189187193`](https://github.com/cdsap/agent-build-reuse/actions/runs/49189187193)) | `106.6 s` | `109.8 s` (`406 EX / 202 FC`) | **`46.9 s`** (**-56.0%** vs clean, **-57.3%** vs HTTP cache) | **`2.76 s`** capture / **`1.97 s`** restore (`23` artifacts) | **`79.1 s`** (**-25.8%** vs clean) | **`0 EX / 809 UTD`** / `16 EX / 793 UTD` |
| **200-module JVM — Batched Gzip CAS** (`24,434` files → `11,093` unique blobs, `3,229` cross-run dedup) ([Run `49190886797`](https://github.com/cdsap/agent-build-reuse/actions/runs/49190886797)) | `122.8 s` | `97.6 s` (`406 EX / 202 FC`) | **`77.9 s`** (**-36.6%** vs clean, **-20.2%** vs HTTP cache) | `13.5 s` 1st / **`1.73 s`** 2nd dedup / **`10.6 s`** restore | **`76.0 s`** (**-38.1%** vs clean) | **`0 EX / 809 UTD`** / `15 EX / 794 UTD` |

> **Scale takeaways:** Pairing official `gradle/actions/setup-gradle@v6` with `--bundle-shards 16` and same-filesystem atomic staging restores **120 modules (`14,757` files) in `0.92 s`** (`26.0 s` total, **-61.1% vs clean**) and **200 modules (`24,434` files, `128.3 MB`) in `1.97 s`** (`46.9 s` total, **-56.0% vs clean / -57.3% vs warm HTTP cache**). Batched gzip CAS (`POST /cas/batch-put` & `/cas/batch-get` + server presence cache) cuts 120m CAS WAN restore **5.5×** (`35.0 s → 6.35 s`) and 2nd-capture 100% dedup **7.8×** (`6.61 s → 0.85 s`), while `--fallback-ancestors` restores parent checkpoints on synthetic GitHub PR merge commits (`10–16` tasks compiled incrementally vs `489–809` total).

## Build the Native Go Binaries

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

- [CLI & Cloud Run Server Reference (`cli/`)](cli/README.md)
- [Ephemeral GCP Deployment Guide (Cloud Run + GCS + Terraform)](docs/gcp-ephemeral-deployment.md)
- [GCP Terraform Module Reference (`infra/terraform/gcp/`)](infra/terraform/gcp/README.md)
- [Sample GitHub Actions GCP Cloud Run Workflow](docs/examples/github-actions-gcp-cloudrun.yml)
- [Sample GitHub Actions Generic Agent-to-CI Workflow](docs/examples/github-actions-agent-to-ci.yml)
- [ADR-0001: Bootstrap & MVP Scope](docs/adr/0001-bootstrap-and-mvp-scope.md)
- [Trust & Storage Contract (v1)](docs/trust-and-storage-contract.md)
- [ABR-02 Incremental Transfer Spike Report](docs/benchmarks/abr-02-incremental-transfer-spike.md)
- [ABR-11 Selective Transfer & CAS Spike Report](docs/benchmarks/abr-11-selective-transfer-spike.md)
- [ABR-13 ProjectGenerator Scale Benchmarks (JVM & Android)](docs/benchmarks/abr-13-projectgenerator-scale-benchmarks.md)
- [Live GCP Cloud Run + GCS + GitHub Actions E2E Report (up to 120 Modules)](docs/benchmarks/live-gcp-github-actions-e2e.md)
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
