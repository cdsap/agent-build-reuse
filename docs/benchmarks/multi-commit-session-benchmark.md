# Multi-Commit Coding-Agent Session Benchmark (10 Sequential Commits: Sharded Archive vs Batched CAS)

Reproducible runner: [`benchmarks/multi-commit-session/run-multi-commit-bench.sh`](../../benchmarks/multi-commit-session/run-multi-commit-bench.sh)

## Workload Setup
- **Project:** `100` Gradle modules × `120` output files/module = **`12,000` files (`~60 MB` uncompressed per commit)**
- **Agent session:** **`10` sequential Git commits**
  - Commit 1: Initial full build (`100` modules)
  - Commits 2–10: Realistic iterative edits touching **`2` modules (`240` files, `2%` of codebase)** per commit
- **Transport modes tested against live `agent-build-reuse-server`:**
  1. `--transport archive --bundle-shards 16` (16 deterministic size-balanced ZIP shards)
  2. `--transport cas` (batched gzip `POST /cas/batch-put` + `/cas/batch-get` + `POST /cas/missing`)
- **Restore runners tested per commit:** Cold fresh checkout vs persistent runner with `--local-cas-dir`.

---

## Measured Results

### 10-Commit Cumulative Summary

| Metric (10 Commits, 100 Modules, 12,000 Files/Commit) | Sharded Archive (`--bundle-shards 16`) | Batched Gzip CAS (`--transport cas`) | Winner |
| --- | ---: | ---: | --- |
| **Total Capture Time (10 commits)** | **`7,922 ms`** (`1.32 s` init + `~735 ms/commit`) | `12,028 ms` (`4.55 s` init + `~830 ms/commit`) | **Sharded Archive (`1.52×` faster)** |
| **Total Cold CI Restore (10 commits)** | **`12,919 ms`** (`1.29 s/commit`) | `18,633 ms` (`1.86 s/commit`) | **Sharded Archive (`1.44×` faster)** |
| **Server Storage Footprint after 10 Commits** | **`7.45 MB`** (`3.41 MB` init + `+0.45 MB/commit`) | `113.44 MB` (`95.75 MB` init + `+1.96 MB/commit`) | **Sharded Archive (`15.2×` smaller)** |
| **Total Uploaded Blob Bytes (Server Metrics)** | **`33.60 MB`** (`160` shard uploads) | `87.97 MB` (`15,160` blob uploads, `56` batch PUTs) | **Sharded Archive (`2.6×` less egress)** |
| **Cross-Commit Deduplication Ratio** | **`78.8%` warm local shard hits** (`34/160` server hits on warm restores) | **`88.2%` CAS file dedup** (`105,840` `/cas/missing` hits / `14,160` misses) | CAS (file-level) / Archive (shard-level) |

### Per-Commit Breakdown: Sharded Archive (`--bundle-shards 16`)

| Commit | Edited Modules | Capture (ms) | Cold Restore (ms) | Warm `--local-cas-dir` Restore (ms) | Server Disk (MB) | Cumulative Uploaded (MB) |
| ---: | --- | ---: | ---: | ---: | ---: | ---: |
| 1 | initial (`100`) | `1,318` | `1,208` | `1,300` | `3.41` | `3.36` |
| 2 | `mod-001, mod-002` | `759` | `1,263` | `1,296` | `3.91` | `6.72` |
| 3 | `mod-003, mod-004` | `718` | `1,328` | `1,283` | `4.40` | `10.08` |
| 4 | `mod-005, mod-006` | `720` | `1,285` | `1,322` | `4.83` | `13.44` |
| 5 | `mod-007, mod-008` | `754` | `1,275` | `1,324` | `5.25` | `16.80` |
| 6 | `mod-009, mod-010` | `733` | `1,289` | `1,303` | `5.68` | `20.16` |
| 7 | `mod-011, mod-012` | `753` | `1,303` | `1,257` | `6.11` | `23.52` |
| 8 | `mod-013, mod-014` | `724` | `1,316` | `1,263` | `6.53` | `26.88` |
| 9 | `mod-015, mod-016` | `708` | `1,359` | `1,191` | `6.96` | `30.24` |
| 10 | `mod-017, mod-018` | `735` | `1,293` | `1,301` | `7.45` | `33.60` |

### Per-Commit Breakdown: Batched Gzip CAS (`--transport cas`)

| Commit | Edited Modules | Capture (ms) | Cold Restore (ms) | Warm `--local-cas-dir` Restore (ms) | Server Disk (MB) | Cumulative Uploaded (MB) |
| ---: | --- | ---: | ---: | ---: | ---: | ---: |
| 1 | initial (`100`) | `4,554` | `1,819` | `4,077` | `95.75` | `60.48` |
| 2 | `mod-001, mod-002` | `817` | `1,927` | `1,852` | `97.72` | `63.53` |
| 3 | `mod-003, mod-004` | `825` | `1,903` | `1,874` | `99.68` | `66.58` |
| 4 | `mod-005, mod-006` | `826` | `1,902` | `1,822` | `101.65` | `69.64` |
| 5 | `mod-007, mod-008` | `835` | `1,873` | `1,827` | `103.61` | `72.69` |
| 6 | `mod-009, mod-010` | `828` | `1,770` | `1,887` | `105.58` | `75.75` |
| 7 | `mod-011, mod-012` | `848` | `1,908` | `1,875` | `107.54` | `78.80` |
| 8 | `mod-013, mod-014` | `843` | `1,857` | `1,878` | `109.51` | `81.86` |
| 9 | `mod-015, mod-016` | `834` | `1,889` | `1,863` | `111.47` | `84.91` |
| 10 | `mod-017, mod-018` | `818` | `1,785` | `1,827` | `113.44` | `87.97` |

---

## Engineering Takeaways

1. **Sharded Archive (`--bundle-shards 16`) stays the best default even across 10-commit coding-agent branches:** Because each shard ZIP is deterministically packed and content-addressed by SHA-256, editing `2/100` modules leaves `~14/16` shards byte-identical — growing server storage by only **`+0.45 MB/commit`** (`7.45 MB` total across 10 commits) vs **`113.44 MB`** for individual uncompressed CAS blobs (**15.2× smaller**), while also staying **`1.52×` faster** on capture and **`1.44×` faster** on restore.
2. **Batched Gzip CAS shines for per-file deduplication on incremental commits:** Commits 2–10 hit **`88.2%`** server-side `/cas/missing` deduplication (`105,840` hits / `14,160` misses), uploading only **`+3.05 MB`** per commit in **`~825 ms`**, and `--local-cas-dir` avoided re-downloading **`87.3%`** of blobs across commits on persistent runners. Use `--transport cas` when build outputs are dominated by large incompressible assets (`.so`, `.dex`, media) or edits scatter across every shard simultaneously.
