# Multi-commit coding-session benchmark

This benchmark compares ten sequential commit-sized changes using the production
implementations behind `--transport archive --bundle-shards 16`, `--transport cas`,
and CAS restore with `--local-cas-dir`. The reproducible runner is
[`run_multi_commit_session.py`](../../benchmarks/scripts/run_multi_commit_session.py).

## Workload and controls

The runner generates 24 Kotlin/JVM modules in a dependency chain, with 16 classes
per module (384 Kotlin source files). After an untimed baseline compilation, it
applies 1, 2, 3, 1, 2, 3, 1, 2, 3, 1 cumulative file edits across modules and runs
Gradle `classes --no-build-cache --no-daemon` after each change. Each edit adds a
private implementation method, changing compiled bytecode without intentionally
changing the public API. These are ten simulated branch commits: the runner makes
no Git writes, and records each source state's SHA-256 and edited paths instead
of creating commit objects. This isolates transport behavior from Git hooks and
preserves the caller's repository metadata.

The measured profile is `outputs-only`, with explicit
`module-*/build/classes/kotlin/main` roots. Each capture contains 408 files:
384 class files plus 24 Kotlin module metadata files. The archive adapter receives
16 as its shard limit; the 24-root workload produces **16 actual archive shards**.
Smaller `--modules` values are supported but produce at most one shard per root.
This is a synthetic compilation workload, not a measurement of an existing
application or a complete incremental-history checkpoint.

Each transport has a separate initially empty filesystem object store behind the
real scoped HTTP server on loopback. Thus CAS never benefits from archive blobs
or the other CAS variant's earlier captures. The Go helper invokes the same
capture/restore adapters and `CachingBlobStore` used by the CLI; it does not time
CLI startup, checkpoint publication, Git binding, discovery, compilation, or
post-restore builds. It uses public fixture authentication, with no external
account or credentials. Client connections are recreated per operation; the
server and its positive-presence cache persist for the session. Transport order
rotates each commit.

For every capture, the runner restores twice into an empty consumer directory,
checking every captured file's relative path and SHA-256 against the producer.
The CAS-local variant keeps one initially empty local cache across all ten states.
Its first restore at commit 1 fills that cache; subsequent first restores benefit
from prior commits, and the immediately repeated restore is fully warm. Archive
and plain CAS repeated restores still fetch over HTTP; only filesystem/OS caches
may be warm. Clearing consumer outputs before each restore prevents a no-op
restore from being reported as a cache win.

## Metric definitions

- **Capture / restore:** monotonic wall time around the production adapter call,
  including hashing, ZIP compression or batch transfer, and restore installation.
  Filesystem footprint scans and byte verification occur outside the timer.
- **Cumulative capture:** sum of capture times through that source state, separately
  for each transport.
- **Store bytes:** cumulative logical file lengths in the isolated backend, retaining
  all ten states' blobs and manifests without GC. Archive is compressed ZIP data;
  CAS is uncompressed content-addressed file data plus file manifests. Checkpoint
  records and filesystem allocation overhead are excluded.
- **Local cache bytes:** logical lengths of cached file blobs and manifests, shown
  separately from backend storage. Add both for total CAS-local storage usage.
- **Cross-commit CAS byte deduplication:** `sum(dedup_bytes) /
  sum(uploaded_bytes + dedup_bytes)` over commits **2–10**. Counters come from CAS
  capture's unique file digests, excluding manifest bytes and repeated references
  within one snapshot. Commit 1 is excluded because it has no preceding captured
  state. This byte-weighted ratio is not archive compression or total disk savings.

The raw JSON also records per-commit uploaded/deduplicated blob counts and bytes,
HTTP request counts, compilation time, source-state identifiers, and environment.

## Reproduce

Requires Go 1.24+, Python 3.10+, and JDK 17. Gradle 9.7.1 and Kotlin 2.4.0 are pinned
in the repository wrapper and generated fixture respectively.

```bash
python3 benchmarks/scripts/run_multi_commit_session.py \
  --out benchmarks/results/session-run \
  --gradle-user-home "$PWD/benchmarks/results/session-gradle-home"
```

The results directory must not already exist. For offline operation, preseed the
**disposable** Gradle home with wrapper and dependency caches and add `--offline`.
The measured run used that option. The runner removes its temporary projects,
object stores, local CAS cache, and Go compilation cache after saving the results.
Its explicitly supplied Gradle home remains available for repeated sessions.

`results.json` contains the evidence; `report.md` contains a generated measurement
table, and `build.log` records the baseline plus ten successful compilations.
Increase `--modules` or `--files` for larger workloads. Run several complete
sessions in new directories before drawing performance conclusions.

## Measured result

Measured 2026-12-15T12:18:57.052177+00:00 on macOS-27.2.1-arm64-arm-64bit-Mach-O, Python 3.14.3, go version go1.26.2 darwin/arm64, and Zulu JDK 17.0.18. Production adapter base revision: `eaae9d10c0b0c7e22bbc6579567e9a8497c20b6d`. The runner/helper were uncommitted additions in this worktree. One complete session was measured.

Raw evidence: [multi-commit-session-raw.json](../../benchmarks/results/multi-commit-session-raw.json).

| Variant | Total capture (ms) | Median capture (ms) | Final backend bytes | Median restore (ms) | Median repeat restore (ms) | Final local cache bytes |
|---|---:|---:|---:|---:|---:|---:|
| archive | 147.42 | 14.56 | 1801780 | 25.56 | 25.90 | 0 |
| cas | 237.68 | 17.25 | 959805 | 65.56 | 63.42 | 0 |
| cas-local | 234.32 | 17.88 | 959805 | 51.81 | 37.54 | 959805 |

All **60 restores** matched the producer byte for byte. Every CAS capture used `POST /cas/missing` and `POST /cas/batch-put`; plain CAS restores used batch-get. All ten fully warm CAS-local repeat restores issued **zero HTTP requests**. These are transport-adapter measurements, so there is no checkpoint metadata fetch in that count.

CAS backend storage overtook archive in space efficiency at commit 6 and ended at 959,805 bytes versus 1,801,780 bytes (**46.7% less**). CAS-local had the same backend footprint plus 959,805 local-cache bytes (1,919,610 bytes combined). Archive was faster for capture and restore on this small, low-latency workload; the local cache removed network reads without beating archive restore time. No WAN/GCS latency, billing, filesystem allocation, or large-project conclusion can be inferred from this single local session.

The first CAS capture includes the initial full upload; steady-state captures upload only changed file digests and rewritten manifests. Archive growth includes changed compressed shards and size-based root rebalancing. Timings are single samples on an uncontrolled host, with no confidence interval.

## Per-commit measurements

Times are milliseconds; storage is logical bytes, including retained CAS manifests.

| Commit | Variant | Capture | Cumulative capture | Store bytes | Restore | Repeat restore | Local cache bytes |
|---|---|---:|---:|---:|---:|---:|---:|
| 1 | archive | 14.52 | 14.52 | 404822 | 31.65 | 30.48 | 0 |
| 1 | cas | 82.21 | 82.21 | 865120 | 38.25 | 60.54 | 0 |
| 1 | cas-local | 73.91 | 73.91 | 865120 | 100.74 | 33.22 | 865120 |
| 2 | archive | 14.30 | 28.82 | 471967 | 18.61 | 20.23 | 0 |
| 2 | cas | 18.20 | 100.41 | 875556 | 69.16 | 64.12 | 0 |
| 2 | cas-local | 17.65 | 91.56 | 875556 | 34.85 | 31.46 | 875556 |
| 3 | archive | 14.94 | 43.76 | 572844 | 25.87 | 26.20 | 0 |
| 3 | cas | 17.21 | 117.62 | 891297 | 64.21 | 66.38 | 0 |
| 3 | cas-local | 17.85 | 109.42 | 891297 | 72.76 | 63.22 | 891297 |
| 4 | archive | 14.31 | 58.07 | 640076 | 25.02 | 26.81 | 0 |
| 4 | cas | 16.72 | 134.34 | 896602 | 66.22 | 62.72 | 0 |
| 4 | cas-local | 17.90 | 127.31 | 896602 | 61.77 | 41.16 | 896602 |
| 5 | archive | 14.33 | 72.40 | 774661 | 23.58 | 26.20 | 0 |
| 5 | cas | 18.73 | 153.07 | 907125 | 62.11 | 69.43 | 0 |
| 5 | cas-local | 18.08 | 145.40 | 907125 | 38.09 | 34.73 | 907125 |
| 6 | archive | 15.32 | 87.72 | 976619 | 24.29 | 25.45 | 0 |
| 6 | cas | 17.35 | 170.42 | 922869 | 67.34 | 58.72 | 0 |
| 6 | cas-local | 18.01 | 163.40 | 922869 | 42.75 | 36.06 | 922869 |
| 7 | archive | 15.50 | 103.22 | 1077614 | 26.22 | 25.61 | 0 |
| 7 | cas | 16.62 | 187.03 | 928176 | 64.15 | 64.97 | 0 |
| 7 | cas-local | 17.41 | 180.82 | 928176 | 56.48 | 50.67 | 928176 |
| 8 | archive | 15.30 | 118.53 | 1313287 | 25.26 | 24.00 | 0 |
| 8 | cas | 16.17 | 203.20 | 938702 | 66.07 | 60.86 | 0 |
| 8 | cas-local | 17.48 | 198.29 | 938702 | 47.14 | 50.09 | 938702 |
| 9 | archive | 14.30 | 132.82 | 1599707 | 26.12 | 24.99 | 0 |
| 9 | cas | 17.29 | 220.49 | 954497 | 65.06 | 62.21 | 0 |
| 9 | cas-local | 18.16 | 216.46 | 954497 | 65.54 | 38.72 | 954497 |
| 10 | archive | 14.60 | 147.42 | 1801780 | 27.20 | 30.21 | 0 |
| 10 | cas | 17.19 | 237.68 | 959805 | 66.61 | 64.85 | 0 |
| 10 | cas-local | 17.86 | 234.32 | 959805 | 46.71 | 36.36 | 959805 |

Cross-commit byte deduplication (commits 2–10; excludes manifests):

- cas: 99.45%
- cas-local: 99.45%

## Separate synthetic-output CLI benchmark

The [shell runner](../../benchmarks/multi-commit-session/run-multi-commit-bench.sh)
uses 100 modules with 120 synthetic output files per module and ten actual Git
commits in temporary workspaces. It compares archive and CAS through the CLI,
including checkpoint publication and restores into fresh clones, with a persistent
local CAS cache for the cached restore variant. It does not compile Kotlin sources.
Its workload and timing boundaries differ from the adapter benchmark above; the
measurements in this report apply only to the Python runner.
