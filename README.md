# Agent Build Reuse

Reuse coding-agent Gradle build work in CI by capturing validated source state, promoting relevant native Gradle Build Cache entries, and (where safe and beneficial) transferring project outputs and compatible incremental execution state.

Reference implementation for test-class attestation reuse: [`cdsap/agent-test-reuse`](https://github.com/cdsap/agent-test-reuse).

## Architecture & Modules

```text
agent-build-reuse/
  core/                 # Versioned contracts, canonical JSON, digests, validation, local storage (no Gradle dependency)
  cli/                  # CLI coordinator for sessions, checkpoints, promotion, restoration
  gradle-integration/   # Gradle settings plugin, build-event tracking, native build-cache staging
  project-state/        # Project output / incremental history capture & restore contracts
  test-evidence/        # Separate optional adapter for agent-test-reuse (M4)
  benchmarks/           # Reproducible JVM & Android benchmark fixtures and spike scripts
  docs/                 # ADRs, trust/storage contract, and benchmark reports
```

See [ADR-0001](docs/adr/0001-bootstrap-and-mvp-scope.md) and [Trust & Storage Contract](docs/trust-and-storage-contract.md).

## Roadmap & Issues

| ID | Issue | Milestone | Priority |
|---|---|---|---|
| ABR-01 | [#1 — Bootstrap agent-build-reuse and define shared checkpoint contracts](https://github.com/cdsap/agent-build-reuse/issues/1) | M0 — Feasibility | P0 |
| ABR-02 | [#2 — Spike: can Gradle project outputs and incremental history be transferred?](https://github.com/cdsap/agent-build-reuse/issues/2) | M0 — Feasibility | P0 |
| ABR-03 | [#3 — Implement working-tree identity and agent session journal](https://github.com/cdsap/agent-build-reuse/issues/3) | M1 — Agent-aware cache | P0 |
| ABR-04 | [#4 — Collect Gradle invocation and task execution outcomes](https://github.com/cdsap/agent-build-reuse/issues/4) | M1 — Agent-aware cache | P0 |
| ABR-05 | [#5 — Implement native Gradle Build Cache staging service](https://github.com/cdsap/agent-build-reuse/issues/5) | M1 — Agent-aware cache | P0 |
| ABR-06 | [#6 — Select final checkpoint and promote relevant native cache entries](https://github.com/cdsap/agent-build-reuse/issues/6) | M1 — Agent-aware cache | P0 |
| ABR-07 | [#7 — Capture and restore project outputs and compatible incremental state](https://github.com/cdsap/agent-build-reuse/issues/7) | M2 — Project checkpoint | P0 |
| ABR-08 | [#8 — Integrate Git hooks and agent lifecycle events](https://github.com/cdsap/agent-build-reuse/issues/8) | M3 — Automated handoff | P1 |
| ABR-09 | [#9 — Implement scoped remote checkpoint storage and CI restoration](https://github.com/cdsap/agent-build-reuse/issues/9) | M3 — Automated handoff | P1 |
| ABR-10 | [#10 — Integrate and harden agent-test-reuse attestations](https://github.com/cdsap/agent-build-reuse/issues/10) | M4 — Extensions | P2 |
| ABR-11 | [#11 — Spike: selective native cache promotion and content-addressed project state](https://github.com/cdsap/agent-build-reuse/issues/11) | M4 — Extensions | P2 |
| ABR-12 | [#12 — Validate complete agent-to-CI workflow and define release gate](https://github.com/cdsap/agent-build-reuse/issues/12) | M3 — Automated handoff | P1 |

## Development

```bash
./gradlew check
```

## Benchmarks (ABR-02 Spike)

See [benchmarks/README.md](benchmarks/README.md) and [docs/benchmarks/abr-02-incremental-transfer-spike.md](docs/benchmarks/abr-02-incremental-transfer-spike.md) for the reproducible JVM/Android fixtures, Linux container harness, and measured results.
