# ABR-11 Spike Report: Selective Native Cache Promotion & Content-Addressed Project State

**Issue:** [ABR-11 (#11)](https://github.com/cdsap/agent-build-reuse/issues/11)  
**Prototypes:**
- [`VersionGatedKeyAttributionSelector`](../../core/src/main/kotlin/io/github/cdsap/agentbuildreuse/core/checkpoint/TaskCacheKeyAttribution.kt)
- [`ContentAddressedProjectStateAdapter`](../../project-state/src/main/kotlin/io/github/cdsap/agentbuildreuse/projectstate/ContentAddressedProjectStateAdapter.kt)
- [`SelectiveRestoreEstimator`](../../project-state/src/main/kotlin/io/github/cdsap/agentbuildreuse/projectstate/ContentAddressedProjectStateAdapter.kt)

## 1. Version-Gated Task-to-Native-Key Attribution

- **Baseline (ABR-06):** Fresh-workspace validation runs the final source tree against local staging and observes every cache hit/store cleanly using only public Gradle APIs (`BuildCacheService`). Correctness is guaranteed, at the cost of a validation build on the producer.
- **Optimization (`VersionGatedKeyAttributionSelector`):** Maintains the latest verified `(taskPath -> nativeKey)` observation per task across session iterations (preserving keys for earlier `UP-TO-DATE` tasks).
- **Supported Gradle versions:** Explicitly version-gated (prototype allowlist: `9.7.1`).
- **Cases where key attribution is unavailable (triggers automatic fallback to ABR-06 baseline):**
  - Unsupported Gradle version (internal build-operation listener contracts may differ)
  - Artifact transforms or included builds lacking complete telemetry
  - Any required validation task without an observed key record

## 2. Content-Addressed File Deduplication vs. Monolithic Zip Archives

| Aspect | Zip Archive (`ArchiveProjectStateAdapter`) | Content-Addressed Store (`ContentAddressedProjectStateAdapter`) |
|---|---|---|
| Upload bytes on 20% source delta (80% files unchanged) | 100% of compressed archive re-uploaded | **~20% newly uploaded bytes** (80% deduplicated by SHA-256) |
| Object count & HTTP request overhead | 1 object per owned root (low RTT overhead) | 1 object per unique file + 1 tree manifest (higher small-file RTT / GC metadata overhead) |
| Garbage collection complexity | Simple checkpoint-level reachability | Reference-counted / mark-and-sweep across shared file blobs |
| Best suited for | Small/medium workspaces (< 50 MB) or high-latency object stores | Large multi-module repos with frequent iterative checkpoints & batch CAS APIs |

## 3. Critical-Path Cost/Benefit Gate (`SelectiveRestoreEstimator`)

Selective restore must NEVER equate summed serial task times with CI wall-clock savings. `SelectiveRestoreEstimator` compares `measuredCriticalPathAvoidedMs` against `(transferBytes / throughput) + verifyAndUnpackMs` and rejects restore whenever dependency closure coherence is unproven or net wall-clock gain falls below threshold.

## 4. Go / No-Go Decision

- **ABR-06 fresh-validation baseline remains the default** for native cache promotion; `VersionGatedKeyAttributionSelector` is approved only as an opt-in optimization with mandatory fallback when attribution coverage is incomplete.
- **Zip-archive project state (`ArchiveProjectStateAdapter`) remains the default** for single-shot CI handoffs; `ContentAddressedProjectStateAdapter` is recommended for future remote backends that support batched CAS uploads/downloads and reachability-aware GC.
