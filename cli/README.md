# Agent Build Reuse Go CLI & Cloud Run Server (`cli/`)

Pure-Go (`go 1.24`, zero external dependencies) module providing two static binaries:

1. **`agent-build-reuse`** (`./cmd/agent-build-reuse`) — fast native CLI for coding agents, Git hooks, and CI restoration.
2. **`agent-build-reuse-server`** (`./cmd/agent-build-reuse-server`) — scale-to-zero HTTP server (designed for Cloud Run) serving scoped checkpoints, batched CAS blobs, and a scoped native Gradle HTTP Build Cache backed by GCS or local disk.

This is the primary product and release module. It builds independently of the root Kotlin/Gradle build. The optional [`:gradle-integration`](../gradle-integration/) settings plugin supplies Gradle task journaling and staging-cache behavior; it is not required for CLI project-state capture/restore, the Go server, or non-Gradle build systems. The Kotlin `core` reference server is used by the supporting libraries and interoperability tests, not by the deployed Go server. See the [repository layout](../README.md#architecture--repository-layout).

## Build & Test

```bash
cd cli
go vet ./...
go test -race -v ./...

# Build CLI binary
go build -o ../build/bin/agent-build-reuse ./cmd/agent-build-reuse

# Build Cloud Run server binary
go build -o ../build/bin/agent-build-reuse-server ./cmd/agent-build-reuse-server
```

---

## 1. CLI Commands (`agent-build-reuse`)

| Command | Purpose | Key Flags |
|---|---|---|
| `version` | Print CLI version and schema version (`v1`) | — |
| `session [start\|status\|end]` | Manage local agent build sessions | `[<sessionId>]` |
| `run` | Wrap a build command with pre/post Git tree snapshots, argument redaction & Gradle journal injection | `--session <id> -- <cmd...>` |
| `checkpoint [inspect\|create\|promote\|publish]` | Select eligible invocations, promote native Gradle cache entries, and bind commits | `--staged`, `--validate <task>`, `--target-cache <url>`, `--mode [final-validation\|session-all\|key-attributed]`, `--dry-run`, `--checkpoint <id>`, `--commit <ref>` |
| `project-state [capture\|inspect\|restore]` | Capture/restore allowlisted outputs (`outputs-only`, trimming `*/build/kotlin` by default) or same-path `incremental-experimental` history via ZIP (`archive`) or batched `POST /cas/missing` (`cas`) | `--transport [archive\|cas]`, `--profile`, `--path <rel>`, `--quiesce`, `--include-kotlin-ic`, `--remote <url>`, `--token <tok>`, `--signing-secret <sec>`, `--publish-checkpoint`, `--bind-commit <ref>`, `--repo <owner/repo>`, `--gradle-version`, `--java-major`, `--java-vendor`, `--os-family`, `--os-arch` |
| `hooks [install\|uninstall\|pre-commit\|post-commit\|pre-push]` | Manage non-destructive Git hooks (preserves existing user hooks & `core.hooksPath`, recursion guard) | `--strict`, `--validate <task>` |
| `agent-event` | Record Codex / Claude Code lifecycle events (`Stop` never marks a checkpoint final) | `--adapter [codex\|claude-code]`, `--event [SESSION_START\|POST_TOOL_USE\|STOP\|SESSION_END]` |
| `restore` | Fail-open CI restore with synthetic PR merge protection, pre-download workspace-path check, and optional `SelectiveRestoreEstimator` cost gate | `--repo <owner/repo>`, `--namespace <ns>`, `--commit <sha>`, `--remote <url>`, `--token <tok>`, `--signing-secret <sec>`, `--profile`, `--allow-experimental-history`, `--expected-savings-ms <ms>`, `--min-net-gain-ms <ms>` |

### Environment Variables (CLI)

- `AGENT_BUILD_REUSE_PRODUCER_TOKEN`: Bearer token fallback for `project-state capture --remote`.
- `AGENT_BUILD_REUSE_CI_TOKEN`: Read-only bearer token fallback for `restore --remote`.
- `AGENT_BUILD_REUSE_SIGNING_SECRET`: Shared HMAC-SHA256 secret for `X-ABR-Signature` manifest signing/verification.
- `AGENT_BUILD_REUSE_STRICT_HOOKS=true`: Fail Git hooks on declined candidates (default is best-effort).

---

## 2. Cloud Run HTTP Server (`agent-build-reuse-server`)

### Configuration (Environment Variables / Flags)

| Env Var | Flag | Default | Description |
|---|---|---|---|
| `PORT` | `--port` | `8080` | HTTP listen port |
| `ABR_GCS_BUCKET` | `--gcs-bucket` | _(empty)_ | GCS bucket name (enables GCS JSON API backend via Cloud Run metadata server ADC or `GCP_ACCESS_TOKEN`) |
| `ABR_GCS_PREFIX` | `--gcs-prefix` | `abr-v1` | Object key prefix inside GCS bucket |
| `ABR_STORAGE_DIR` | `--storage-dir` | `/tmp/abr-server-data` | Local disk directory when `ABR_GCS_BUCKET` is unset |
| `ABR_REPOSITORY_ID` | — | — | Single-repo mode: `owner/repo` scope |
| `ABR_NAMESPACE` | — | `default` | Single-repo mode: logical namespace |
| `ABR_PRODUCER_TOKEN` | — | — | Single-repo mode: bearer token granted `PRODUCER_WRITE`, `PROMOTER_BIND`, `CI_READ` |
| `ABR_CI_READ_TOKEN` | — | — | Single-repo mode: read-only bearer token granted `CI_READ` only |
| `ABR_SIGNING_SECRET` | `--signing-secret` | _(empty)_ | Optional HMAC-SHA256 signing/verification secret |
| `ABR_TOKENS_JSON` | — | — | Multi-repo mode: JSON array of `ScopedToken` objects (`token`, `subject`, `repositoryId`, `namespace`, `roles`) |
| `ABR_OIDC_ENABLED` | `--oidc` | `false` | Enable keyless GitHub Actions RS256 OIDC JWT verification (grants scoped `CI_READ` only) |
| `ABR_OIDC_AUDIENCE` | `--oidc-audience` | _(empty)_ | Expected JWT `aud` claim when OIDC is enabled |
| `ABR_OIDC_ALLOWED_REPOS` | — | `ABR_REPOSITORY_ID` | Comma-separated allowlist of `owner/repo` repositories permitted to authenticate via GitHub OIDC |
| `GCP_ACCESS_TOKEN` | — | _(empty)_ | Optional OAuth2 token override for local GCS testing (e.g. `gcloud auth print-access-token`); omitted on Cloud Run where metadata ADC is used automatically |

### HTTP Routes & RBAC

| Endpoint | Methods | Allowed Roles | Behavior |
|---|---|---|---|
| `/v1/health`, `/health`, `/healthz` | `GET` | Unauthenticated | Health/readiness probe (`{"status":"ok"}`); use `/v1/health` externally on Cloud Run |
| `/v1/metrics` | `GET` | Any valid scoped token / OIDC JWT | Atomic JSON operational counters (blob/CAS/cache hits, misses, bytes, auth & OIDC counts) |
| `/v1/repos/{repoKey}/{ns}/blobs/sha256/{hex}` | `PUT` / `GET` / `HEAD` | `PUT`: `PRODUCER_WRITE` or `PROMOTER_BIND`; `GET`/`HEAD`: any valid scoped token | Content-addressed SHA-256 verified blobs (`422` on corruption) |
| `/v1/repos/{repoKey}/{ns}/cas/missing` | `POST` | Any valid scoped token | Single-round-trip batched existence check returning missing digests |
| `/v1/repos/{repoKey}/{ns}/cas/blobs/sha256/{hex}` | `PUT` / `GET` / `HEAD` | Same as `/blobs/...` | Per-file CAS blob upload/download |
| `/v1/repos/{repoKey}/{ns}/checkpoints/{id}` | `PUT` / `GET` | `PUT`: `PRODUCER_WRITE` or `PROMOTER_BIND`; `GET`: any valid scoped token | Immutable canonical checkpoint manifest; enforces complete-before-publish (`412` if any blob missing) and HMAC-SHA256 `X-ABR-Signature` |
| `/v1/repos/{repoKey}/{ns}/bindings/commits/{sha}` | `PUT` / `GET` | `PUT`: `PROMOTER_BIND`; `GET`: any valid scoped token | Commit-to-checkpoint binding with `If-None-Match` / `If-Match` optimistic revision checks |
| `/v1/repos/{repoKey}/{ns}/bindings/trees/{sha}` | `GET` | Any valid scoped token | Read-only tree-to-checkpoint lookup |
| `/cache/{nativeKey}` & `/cache/{repoKey}/{ns}/{nativeKey}` | `PUT` / `GET` / `HEAD` | `PUT`: `PRODUCER_WRITE` or `PROMOTER_BIND`; `GET`/`HEAD`: any valid scoped token | Scoped native Gradle HTTP Build Cache stored under `gradle-cache/{repoKey}/{ns}/{nativeKey}` |

### Storage Object Layout (GCS & Local Disk)

```text
<prefix>/
  blobs/sha256/<2-hex>/<sha256>
  manifests/v1/<repoKey>/<namespace>/checkpoints/<checkpointId>.json
  manifests/v1/<repoKey>/<namespace>/checkpoints/<checkpointId>.sig
  bindings/v1/<repoKey>/<namespace>/commits/<commitSha>.json
  bindings/v1/<repoKey>/<namespace>/trees/<treeSha>.json
  gradle-cache/<repoKey>/<namespace>/<nativeGradleCacheKey>
```

## Garbage collection

Stop all readers, writers, capture/publish jobs, and servers using the target store before running destructive GC. There is no distributed GC lock; running GC alongside publication can delete blobs that an in-flight checkpoint is about to reference. Keep access exclusive until the command completes.

```bash
agent-build-reuse gc --dry-run --json
agent-build-reuse gc --store-dir /path/to/store --older-than 7d
agent-build-reuse gc --remote gs://bucket/abr-v1 --older-than 7d --dry-run
agent-build-reuse gc --remote s3://bucket/abr-v1 --older-than 168h --json
```

The default local store is `.agent-build-reuse/store` in the working directory. `--older-than` accepts positive Go durations or day counts (`7d`); its default is seven days. Remote GC supports direct GCS and S3 stores with the same environment authentication as direct capture/publish. HTTP server URLs are not supported.

GC scans the entire configured root/prefix across repositories and namespaces because blobs are shared. It removes checkpoints whose creation time and storage modification time both predate the cutoff, their signatures and commit/tree bindings, and old blobs unreachable from retained checkpoints. It preserves cache payloads, state archives, and files referenced by CAS manifests. Recently modified blobs and unrelated object layouts are retained. Malformed/unsupported checkpoints, bindings, unreadable listings, and invalid CAS manifests abort planning before deletion. Signature sidecars are removed with their checkpoints; GC uses storage access authority and does not authenticate manifest signatures.

`--dry-run` performs the same inspection and prints candidates without deleting. JSON reports include `dryRun`, `cutoff`, `inspected`, `candidates` (key, size, modification time), and `deleted`. Deletion stops at the first error and exits nonzero; the report records completed deletions. Rerun after fixing the error while keeping store access exclusive. GC does not remove empty local directories, staging/session data, native Gradle cache objects, or unrelated objects. Bucket lifecycle TTLs operate independently of GC and can expire referenced data.

For ephemeral S3 infrastructure and GitHub Actions OIDC roles, see [the AWS Terraform module](../infra/terraform/aws/README.md).

### Go and Node/TypeScript

Go captures a workspace-local `GOCACHE`, not `GOMODCACHE`. Set it before building:

```bash
export GOCACHE="$PWD/.gocache"
agent-build-reuse go info
agent-build-reuse go normalize-mtimes
go test -json -count=1 ./... > tests.json
agent-build-reuse project-state capture --build-system go --auto-discover-go \
  --publish-checkpoint --bind-commit HEAD
agent-build-reuse restore --build-system go
```

`--go-cache-dir <path>` overrides `GOCACHE` for discovery; the fallback is
`.gocache`. Absolute paths are accepted only inside the workspace. Symlinked
cache roots and global caches are rejected. Restore into the same relative cache
path and set `GOCACHE` accordingly. `--go-version` and `--node-version` override
runtime version detection; restores reject mismatched runtime versions or OS/arch.
Both ecosystems preserve output mtimes. Go CI restore normalizes tracked source
mtimes; Go's cache keys still determine whether restored entries are usable.
Node restore keeps checkout source mtimes so timestamp-based TypeScript checks
notice edits; use explicit normalization only when source identity is known.

Node discovery supports root projects and nested packages:

```bash
agent-build-reuse node info
agent-build-reuse node normalize-mtimes
npm run build
agent-build-reuse project-state capture --build-system node --auto-discover-node \
  --publish-checkpoint --bind-commit HEAD
agent-build-reuse restore --build-system node
```

Discovery captures `dist`, `.next/cache`, `.turbo`, and `*.tsbuildinfo` (or
`tsbuildinfo`) files. It skips `node_modules`, Git metadata, and generated output
subtrees. Install dependencies separately and rerun the build tool after restore;
framework caches and TypeScript determine what must be rebuilt. Tool versions,
configuration and environment that affect builds should also be included in your
existing context/environment fingerprints.

Go test evidence uses full, uncached runs: `go test -json -count=1 ./...`.
Do not capture selected runs using `-run` or `-skip`; the stream cannot prove that
all subtests were selected. Interrupted packages, failed tests, and skipped
subtests are ineligible. Evidence identifiers include the package import path.

```bash
agent-build-reuse test-evidence capture --go-test-json tests.json
agent-build-reuse test-evidence export-go-skip-args \
  --package example.com/project/pkg --out go-skip-args.txt
mapfile -t skip_args < go-skip-args.txt
go test "${skip_args[@]}" example.com/project/pkg
```

The exporter writes one argument per line and requires a single package import
path. Run that package alone with these arguments. Signature, source, context,
environment, freshness, force-run and dry-run checks use the existing evidence
resolution rules. Use the existing signing options for shared evidence.

The [Go/TypeScript benchmark workflow](../.github/workflows/go-node-benchmarks.yml)
executes real builds on `ubuntu-latest`, reports clean/warm/restored/edited timings,
capture cost and stored bytes, and checks emitted output changes after an edit.
These small fixtures validate functionality on one VM at one path; results do not
claim production speedups. JSON measurements are uploaded as workflow artifacts.
