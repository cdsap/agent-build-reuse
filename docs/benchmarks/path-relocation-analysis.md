# Path-Relocation & Workspace-Path Analysis (Gradle 9.x)

## Why `incremental-experimental` Requires Matching Workspace Paths

Empirical inspection of a real Gradle `9.7.1` project's `.gradle/9.7.1/` PersistentCache files (`cdsap/agent-build-reuse`, 4 modules):

| File | Size | Raw UTF-8 Absolute Workspace Path Occurrences | Storage Structure |
| --- | ---: | ---: | --- |
| `.gradle/9.7.1/executionHistory/executionHistory.bin` | `2,394,344 B` | **`1,933`** | Gradle `BTreePersistentIndexedCache` with varint length-prefixed UTF-8 strings and fixed-page block offsets |
| `.gradle/9.7.1/fileHashes/fileHashes.bin` | `141,533 B` | `0` (hashed) | 128-bit hash-indexed B-tree keys computed over canonical absolute file paths |
| `.gradle/9.7.1/checksums/sha1-checksums.bin` | `38,909 B` | `0` | Hash-indexed checksum lookup |
| `.gradle/9.7.1/fileChanges/last-build.bin` | `1 B` | `0` | Build change marker |

### Why Binary Byte-Patching `.gradle/` History Is Unsafe
1. **Variable-length path corruption:** Replacing `/Users/dev/project` with `/home/runner/work/org/repo` changes byte lengths, breaking Gradle's internal varint string prefixes and B-tree page offsets inside `executionHistory.bin` (triggering `CorruptCacheException` or silent cache resets).
2. **Hashed absolute-path keys in `fileHashes.bin`:** Even equal-length path padding cannot rewrite keys in `fileHashes.bin` because the absolute path is hashed into fixed-width B-tree index keys before insertion. Re-serializing them requires coupling directly to Gradle's private internal `org.gradle.cache.internal.btree` APIs, which change across Gradle minor versions.

---

## Supported CI Restore Modes

| Mode | CLI Flag | Behavior on Path Mismatch | Task Outcome Effect |
| --- | --- | --- | --- |
| **Matched Workspace Path (Recommended)** | `actions/checkout` `path: /tmp/abr-workspace/<repo>` + `--profile incremental-experimental --allow-experimental-history` | Exact match (`WorkspacePathDigest` identical) | **99.6% `UP-TO-DATE`** (`549/551` on `android/nowinandroid`, `0 EX / 809 UTD` on 200m JVM), skipping non-cacheable Android/JVM tasks |
| **Graceful Portable Downgrade** | `--on-path-mismatch downgrade-outputs-only` | Skips path-coupled `.gradle/` history artifacts **before download** (`INCOMPATIBLE_WORKSPACE_PATH`), while still restoring portable `build/` outputs (`OUTPUT_ARCHIVE`, `SHARDED_OUTPUT_ARCHIVE`) and reporting `downgraded=true` | Preserves compiled classes/outputs and Kotlin incremental caches for arbitrary `$GITHUB_WORKSPACE` paths without corrupting `.gradle/` |
| **Strict Fail-Open (Default)** | `--on-path-mismatch fail` | Declines entire checkpoint before any blob download (`WORKSPACE_PATH_MISMATCH_SKIPPED_BEFORE_DOWNLOAD`) | Zero wasted WAN bandwidth; Gradle runs cleanly with native Build Cache |
