# Agent Build Reuse

Reuse coding-agent Gradle build work in CI by capturing validated source state, promoting relevant native Gradle Build Cache entries, and (where safe and beneficial) transferring project outputs and compatible incremental execution state.

Reference implementation for test-class attestation reuse: [`cdsap/agent-test-reuse`](https://github.com/cdsap/agent-test-reuse).

## Architecture & Modules

```text
agent-build-reuse/
  cli/                  # Native Go CLI (zero external dependencies): session, run, checkpoint, project-state, hooks, agent-event, restore
  core/                 # Kotlin/JVM versioned contracts, canonical JSON, digests, working-tree identity, journal, staging store, checkpoint promoter, local & remote HTTP server
  gradle-integration/   # Gradle settings plugin: BuildEventsListenerRegistry task journal, StagingBuildCacheService & version-gated build-op key attribution
  project-state/        # Safe transactional capture & restore adapters (OUTPUTS_ONLY + opt-in INCREMENTAL_EXPERIMENTAL with daemon quiescence guard)
  test-evidence/        # Separate optional adapter for agent-test-reuse (M4)
  benchmarks/           # Reproducible JVM & Android benchmark fixtures, ProjectGenerator scale runner, HTTP cache fixture & Dockerfiles
  docs/                 # ADRs, trust/storage contract, ABR-02/ABR-11/ABR-13 benchmark reports, CI example, release gate & security checklist
```

## Build the Native Go CLI

```bash
cd cli
go build -o ../build/bin/agent-build-reuse ./cmd/agent-build-reuse
```

## CLI Quickstart

```bash
# 1. Start a session and run iterative agent builds (staged locally, zero remote cache writes)
agent-build-reuse session start
agent-build-reuse run -- ./gradlew :app:assemble --build-cache -PagentBuildReuse.stagingCache.enabled=true
agent-build-reuse session status

# 2. After staging final changes: inspect, promote relevant native cache entries, capture outputs & bind commit
agent-build-reuse checkpoint inspect --staged --validate :app:assemble
agent-build-reuse checkpoint promote --staged --validate :app:assemble --target-cache https://cache.internal/repo/
agent-build-reuse project-state capture --profile outputs-only --path app/build/libs
git commit -m "Implement feature"
agent-build-reuse checkpoint publish --checkpoint <id> --commit HEAD

# Optional: install Git hooks (preserves existing hooks & core.hooksPath; best-effort by default)
agent-build-reuse hooks install

# 3. Fresh CI checkout, before Gradle starts (read-only token, fail-open on missing/mismatch/outage)
agent-build-reuse restore --repo org/repo --commit "$GITHUB_SHA" --remote https://checkpoints.internal --profile outputs-only
./gradlew :app:assemble --build-cache
```

## Documentation

- [ADR-0001: Bootstrap & MVP Scope](docs/adr/0001-bootstrap-and-mvp-scope.md)
- [Trust & Storage Contract (v1)](docs/trust-and-storage-contract.md)
- [ABR-02 Incremental Transfer Spike Report](docs/benchmarks/abr-02-incremental-transfer-spike.md)
- [ABR-11 Selective Transfer & CAS Spike Report](docs/benchmarks/abr-11-selective-transfer-spike.md)
- [ABR-13 ProjectGenerator Scale Benchmarks (JVM & Android)](docs/benchmarks/abr-13-projectgenerator-scale-benchmarks.md)
- [Release Gate & Security Checklist](docs/release-gate-and-security.md)
- [Ephemeral GCP Deployment Guide (Cloud Run + GCS + Terraform)](docs/gcp-ephemeral-deployment.md)
- [Sample GitHub Actions Agent-to-CI Workflow](docs/examples/github-actions-agent-to-ci.yml)
- [Sample GitHub Actions GCP Cloud Run Workflow](docs/examples/github-actions-gcp-cloudrun.yml)

## Development

```bash
# Test and build the native Go CLI
(cd cli && go vet ./... && go test -race ./... && go build ./cmd/agent-build-reuse)

# Validate all Kotlin/Gradle modules and Go-CLI-to-Kotlin-server interop
./gradlew check --no-daemon --stacktrace
```
