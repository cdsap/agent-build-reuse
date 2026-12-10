# ADR-0001: Repository Bootstrap, Reuse from `agent-test-reuse`, and MVP Scope

**Status:** Accepted  
**Date:** 2026-12-10  
**Related Issues:** [ABR-01 (#1)](https://github.com/cdsap/agent-build-reuse/issues/1), [ABR-02 (#2)](https://github.com/cdsap/agent-build-reuse/issues/2)

## Context

Coding agents execute multiple iterative Gradle builds while editing source code before committing and pushing. Standard Gradle remote build caches either miss intermediate local work or require publishing speculative iterations into a shared cache. `agent-build-reuse` captures validated final source state, promotes relevant native Gradle build cache entries, and (where proven safe by [ABR-02 (#2)](https://github.com/cdsap/agent-build-reuse/issues/2)) transfers project outputs and compatible incremental execution state to fresh CI checkouts.

The reference implementation [`cdsap/agent-test-reuse`](https://github.com/cdsap/agent-test-reuse) established several useful Gradle/Kotlin patterns (Gradle 9.7.1, `kotlinx.serialization`, SHA-256 streaming helpers, local filesystem storage, Configuration Cache-safe design), while also surfacing specific limitations that must not be carried over into a build-state reuse system.

## Decisions

### 1. Multi-module Kotlin/JVM structure with a Gradle-free `:core`

```text
agent-build-reuse/
  core/                 # versioned models, canonical JSON, digests, validation, storage interfaces & LocalFileStore
  cli/                  # CLI coordinator (sessions, checkpoints, promotion, restoration)
  gradle-integration/   # Gradle settings plugin, build-event tracking, native build-cache staging
  project-state/        # capture / restore adapters and compatibility profiles
  test-evidence/        # separate optional adapter for agent-test-reuse (M4 / ABR-10)
  benchmarks/           # JVM / Android fixtures and reproducible ABR-02 spike harnesses
  docs/                 # ADRs, trust model, protocol and benchmark reports
```

- **`:core` has zero Gradle runtime dependencies.** This keeps the CLI coordinator, storage backends, and future non-Gradle adapters independent of Gradle's classpath and API lifecycle.
- **Versioned CLI ↔ Gradle boundary:** Communication uses schema-versioned JSON contracts (`schemaVersion = 1`) and explicit Gradle property keys (`GradleIntegrationProtocol`).
- **`:test-evidence` is isolated:** Test-class skipping (`agent-test-reuse`) is an optional extension in M4 ([ABR-10 (#10)](https://github.com/cdsap/agent-build-reuse/issues/10)), never a dependency of `:core` or the MVP.

### 2. What we reused vs. redesigned from `cdsap/agent-test-reuse`

| Area | `agent-test-reuse` pattern | Decision in `agent-build-reuse` |
|---|---|---|
| Serialization | `kotlinx.serialization.json` with `CanonicalJson` | **Adapted & hardened:** Recursive canonical sorting of all nested `JsonObject`s, strict unknown-key rejection, and explicit `schemaVersion` checking prior to deserialization (`UnsupportedSchemaVersionException`). |
| Hashing | `Fingerprint.kt` streaming SHA-256 + `hashClasspath` using `file.absolutePath` | **Redesigned:** Reused streaming SHA-256 (`Digests`), **dropped absolute-path hashing**. Directory hashing (`sha256RelativeDirectory`) uses only normalized relative paths so digests remain portable across checkouts. |
| Local store | `FileEvidenceStore.kt` using fixed `<name>.tmp` + `ATOMIC_MOVE` | **Redesigned:** Always creates unique temporary files (`Files.createTempFile`), enforces strict identifier/namespace/logical-path validation, verifies SHA-256 integrity on every read (`CorruptedBlobException`), and uses link-based atomic no-overwrite semantics for immutable blobs/manifests plus CAS locking for commit bindings. |
| Domain models | Test-task-specific `TestEvidenceManifest` | **Replaced for build reuse:** Introduced independent versioned records (`AgentSession`, `SourceState`, `BuildInvocation`, `TaskExecution`, `CacheEntry`, `StateArtifact`, `Checkpoint`, `CommitBinding`). |

### 3. MVP scope and safety boundaries

- **In scope (M0–M3):**
  - Feasiblity benchmarking of JVM/Android output + incremental history transfer ([ABR-02 (#2)](https://github.com/cdsap/agent-build-reuse/issues/2)).
  - Git working-tree identity and isolated session journaling ([ABR-03 (#3)](https://github.com/cdsap/agent-build-reuse/issues/3)).
  - Gradle invocation/task tracking and native HTTP build-cache staging ([ABR-04 (#4)](https://github.com/cdsap/agent-build-reuse/issues/4), [ABR-05 (#5)](https://github.com/cdsap/agent-build-reuse/issues/5)).
  - Correctness-first final checkpoint selection and scoped native cache promotion ([ABR-06 (#6)](https://github.com/cdsap/agent-build-reuse/issues/6)).
  - Safe project-state capture/restore gated by ABR-02's go/no-go threshold ([ABR-07 (#7)](https://github.com/cdsap/agent-build-reuse/issues/7)).
  - Git hooks, scoped remote storage, and CI restoration ([ABR-08 (#8)](https://github.com/cdsap/agent-build-reuse/issues/8), [ABR-09 (#9)](https://github.com/cdsap/agent-build-reuse/issues/9), [ABR-12 (#12)](https://github.com/cdsap/agent-build-reuse/issues/12)).
- **Explicit non-goals for MVP:**
  - Daemon memory or sandbox migration.
  - Fabricating or bypassing Gradle task validation.
  - Publishing into shared production build caches from untrusted agents.
  - Bundling Gradle User Home or Configuration Cache in project-state archives.
  - Enabling experimental incremental history without explicit opt-in and strict compatibility validation.

## Consequences

- Every subsequent milestone builds on deterministic, schema-versioned contracts with strict validation at storage boundaries.
- Consumer fallback is always fail-open to normal Gradle execution whenever a blob is missing, corrupted, incompatible, or from an unsupported schema version.
