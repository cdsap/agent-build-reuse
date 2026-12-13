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

Validated end-to-end across ephemeral GCP Cloud Run v2 + GCS stacks (`us-central1`) and fresh GitHub Actions `ubuntu-latest` runners (empty `~/.gradle`, keyless RS256 GitHub OIDC auth, HMAC-SHA256 signed manifests):

| Scenario | Cold CI | Warm GCS `HttpBuildCache` | Keyless OIDC Checkpoint Restore + Gradle | WAN Capture / Restore | Outcomes |
|---|---:|---:|---:|---:|---|
| **120-module JVM (`ProjectGenerator`, `122` dirs, `14,756` files, `489` tasks) — `archive`** ([Run `49061073608`](https://github.com/cdsap/agent-build-reuse/actions/runs/49061073608)) | `127.2 s` | `109.7 s` (`246 EX / 122 FC`) | **`81.4 s`** (**-36.0%** vs cold, **-25.8%** vs HTTP cache) | **`2.75 s`** capture / **`2.54 s`** restore (`129` ZIPs, `14.5 MB`) | **`0 EX / 489 UTD`** |
| **120-module JVM (`ProjectGenerator`, `14,756` files → `6,868` unique blobs) — `cas`** ([Run `49061987789`](https://github.com/cdsap/agent-build-reuse/actions/runs/49061987789)) | `101.2 s` | `100.9 s` (`246 EX / 122 FC`) | `106.4 s` (`71.4 s` Gradle + `35.0 s` raw CAS restore) | `29.3 s` 1st / **`7.38 s`** 2nd (`0` uploaded, 100% dedup) | **`0 EX / 489 UTD`** |
| **4-module Kotlin/Gradle repo (`507` CAS blobs, concurrent 16-worker pool)** ([Run `48927329291`](https://github.com/cdsap/agent-build-reuse/actions/runs/48927329291) / [`48971664143`](https://github.com/cdsap/agent-build-reuse/actions/runs/48971664143)) | `53.0 s` | `35.0 s` (`1 EX / 5 FC`) | `52.6 s` (`0.62 s` `archive` restore) | `1.41 s` `archive` / `6.40 s` 1st & **`2.43 s`** 2nd `cas` (`8.27 s` OIDC restore, `7.5×`–`10.7×` vs sequential) | **`0 EX / 6 UTD`** |

> **Transport takeaway:** On ephemeral CI runners with no local blob cache, `--transport archive` (16-worker compressed ZIPs) restores **120 modules (`14,756` files) in `2.54 s`** (13.8× faster than raw file-by-file CAS restore) with a `20.9 MB` GCS footprint. Use `--transport cas` when frequent incremental producer uploads benefit from 100% `POST /cas/missing` file deduplication.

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

# 2. Capture, upload to Cloud Run + GCS, sign/publish checkpoint & bind HEAD commit
git commit -m "Implement feature"
agent-build-reuse project-state capture \
  --repo org/repo --profile incremental-experimental --quiesce \
  --path app/build --path .gradle/9.7.1/executionHistory --path .gradle/9.7.1/fileHashes \
  --path .gradle/9.7.1/fileChanges --path .gradle/9.7.1/checksums --path .gradle/buildOutputCleanup \
  --remote "$ABR_SERVER_URL" --token "$ABR_PRODUCER_TOKEN" --signing-secret "$ABR_SIGNING_SECRET" \
  --publish-checkpoint --bind-commit HEAD

# Optional: install Git hooks (preserves existing hooks & core.hooksPath; best-effort by default)
agent-build-reuse hooks install

# 3. Fresh CI checkout, before Gradle starts (read-only token, fail-open on missing/mismatch/outage)
agent-build-reuse restore --repo org/repo --commit "$GITHUB_SHA" --remote "$ABR_SERVER_URL" --profile incremental-experimental --allow-experimental-history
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
