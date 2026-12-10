# Trust Assumptions, Identity, and Storage Contract (v1)

This document defines the foundational invariants enforced by `:core` across both local and remote storage adapters.

## 1. Trust assumptions

1. **Trusted infrastructure only:** Agent producers and CI consumers operate in trusted, repository-scoped environments. Untrusted fork pull requests must never write to privileged namespaces or shared production caches.
2. **Integrity ≠ producer trust:** Content-addressed SHA-256 digests guarantee that bytes were not altered in transit or at rest, not that the producer was authorized. Remote storage ([ABR-09 (#9)](https://github.com/cdsap/agent-build-reuse/issues/9)) must enforce separate producer write credentials, promotion authority, and CI read-only credentials.
3. **Normal Gradle validation remains authoritative:** Restored build-cache entries or project outputs never instruct Gradle to blindly skip validation. Missing, corrupted, or incompatible artifacts must result in a normal Gradle build.
4. **No secrets in manifests or journals:** Command-line arguments and external inputs must be redacted or hashed before persistence. Credentials never enter manifests, blobs, or repository files.

## 2. Repository identity and namespaces

- **`repositoryId`**: Stable logical repository identifier (`owner/repo` or single segment matching `^[A-Za-z0-9][A-Za-z0-9._-]{0,63}(/[A-Za-z0-9][A-Za-z0-9._-]{0,63})?$`). Stored under its SHA-256 key on disk to eliminate path-separator ambiguity.
- **`namespace`**: Lowercase isolation scope (`^[a-z0-9][a-z0-9._-]{0,63}$`, default `default`) separating environments, branches, or trust tiers. Path traversal (`..`), slashes, backslashes, and whitespace are rejected.
- **`logicalPath`**: Module-relative forward-slash path (e.g., `app/build/libs/app.jar`). Leading `/`, backslashes, drive prefixes (`C:`), `.` / `..` segments, and null bytes are rejected.

## 3. Schema versioning and canonical hashing

- Every top-level persisted entity carries `schemaVersion = 1`.
- Deserialization inspects `schemaVersion` before full decoding and throws `UnsupportedSchemaVersionException` for missing or unsupported versions.
- Manifest digests are computed over recursively key-sorted compact UTF-8 JSON (`CanonicalJson.encodeCanonical`), ensuring identical digests across JVM runs, map insertion orders, and round-trips.

## 4. Storage layout and concurrency guarantees (`LocalFileStore`)

```text
<store-root>/
  blobs/
    .staging/                                           # unique temporary files during streaming writes
    sha256/<prefix-2>/<sha256-hex>                      # immutable content-addressed blobs
  manifests/
    v1/<sha256(repositoryId)>/<namespace>/
      checkpoints/<checkpointId>.json                   # immutable canonical checkpoint manifests
  bindings/
    v1/<sha256(repositoryId)>/<namespace>/
      commits/<commitSha>.json                          # commit -> checkpoint binding (CAS/write-once)
      trees/<treeSha>.json                              # tree -> checkpoint binding
```

- **Unique temporary files:** Every write stages into `Files.createTempFile(...)` and cleans up in a `finally` block.
- **Atomic no-overwrite publication:** Immutable blobs and checkpoints use link/atomic-move semantics so concurrent writers never expose partial files and conflicting writes under the same immutable ID fail with `ArtifactConflictException`.
- **Read-time integrity verification:** Every `BlobStore.get` and `BlobStore.verify` recomputes SHA-256 and raises `CorruptedBlobException` on mismatch. `resolveCheckpointByCommit` verifies the checkpoint manifest digest against `CommitBinding.checkpointDigest`.

## 5. Artifact ownership

- `Checkpoint` manifests are immutable once published. All referenced blobs must exist before publishing a checkpoint or binding a commit.
- `StateArtifact` entries declare explicit `logicalPath` roots; restore adapters ([ABR-07 (#7)](https://github.com/cdsap/agent-build-reuse/issues/7)) may only touch explicitly owned state roots and must reject collisions with source or configuration files.
