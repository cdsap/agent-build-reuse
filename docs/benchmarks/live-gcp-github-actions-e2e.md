# Live GCP + GitHub Actions End-to-End Trial Report

This document records the live end-to-end validation of the **Remote Development Agent → GCP Cloud Run + GCS → GitHub Actions** workflow using the ephemeral Terraform stack ([`infra/terraform/gcp/`](../../infra/terraform/gcp/main.tf)), the reusable GitHub Composite Action ([`.github/actions/restore-checkpoint/action.yml`](../../.github/actions/restore-checkpoint/action.yml)), and the 4-job trial workflow ([`.github/workflows/gcp-e2e-trial.yml`](../../.github/workflows/gcp-e2e-trial.yml)).

## Environment

- **GCP Project:** `cache-node` (`us-central1`)
- **Ephemeral Stack:** `abr-trial1-f54a07` (deployed via [`scripts/deploy-gcp.sh`](../../scripts/deploy-gcp.sh), torn down cleanly via [`scripts/teardown-gcp.sh`](../../scripts/teardown-gcp.sh) — `25 resources destroyed`, zero orphaned buckets or Cloud Run services)
- **Server:** Pure-Go `agent-build-reuse-server` on Cloud Run v2 (`min_instance_count = 0`, `512Mi`, `1 vCPU`) backed by GCS (`uniform_bucket_level_access = true`, `public_access_prevention = enforced`, `7`-day TTL)
- **Target Build:** `cdsap/agent-build-reuse` (`:core:compileKotlin :core:compileTestKotlin :project-state:compileKotlin :test-evidence:compileKotlin :gradle-integration:compileKotlin`, Gradle `9.7.1`, Temurin JDK `21`, Linux `ubuntu-latest` `amd64`)
- **All-Green Live Run:** [GitHub Actions Run `48927329291`](https://github.com/cdsap/agent-build-reuse/actions/runs/48927329291) (preceded by diagnostic runs [`48925809836`](https://github.com/cdsap/agent-build-reuse/actions/runs/48925809836) and [`48926791385`](https://github.com/cdsap/agent-build-reuse/actions/runs/48926791385))

## Verified End-to-End Results (Run `48927329291`)

| Job | Runner / Mode | Auth Scope | Gradle Build Time | Task Outcomes | Notes |
| --- | --- | --- | --- | --- | --- |
| `ci-cold-baseline` | Fresh `ubuntu-latest`, `--no-build-cache` | None | `53s` (`1m21s` on run `48926791385`) | `6 executed` | Cold Gradle 9.7.1 download + Kotlin compilation |
| `remote-dev-agent` | Fixed workspace `/tmp/abr-workspace/agent-build-reuse`, `--build-cache` push + checkpoint capture | `ABR_PRODUCER_TOKEN` (`PRODUCER_WRITE` + `PROMOTER_BIND`) | `51s` build + **`1.41s`** capture/upload/sign/bind | `9 artifacts` (`713` files, `5.52 MB` → `1.39 MB` zip) | Published HMAC-SHA256 signed checkpoint `cp-917ec852d166685b` & bound `HEAD` |
| `ci-consumer-restore` | Fresh `ubuntu-latest` at matching path, `--no-build-cache`, reusable Composite Action | `ABR_CI_READ_TOKEN` (`CI_READ` only) + `ABR_SIGNING_SECRET` | **`0.62s`** restore (`4.32s` cold Cloud Run) + `52s` Gradle (`47s` on run `48926791385`) | **`0 executed / 6 UP-TO-DATE`** | Verified write attempt blocked with **`HTTP 403`**; all 9/9 artifacts restored |
| `ci-consumer-http-cache` | Fresh `ubuntu-latest` at different path, standard unmodified Gradle `HttpBuildCache` | `ABR_CI_READ_TOKEN` via HTTP Basic Auth (`username="abr"`) | **`35s`** (`37s` on run `48926791385`) | **`1 executed / 5 FROM-CACHE`** | All 5 Kotlin compile tasks served directly from Cloud Run + GCS |

- **GCS Bucket Footprint (across 3 trial runs):** `152` objects, `5.34 MB` total in `gs://abr-trial1-f54a07-cache` (destroyed cleanly on teardown).
- **Fixed Cold-Runner Observation:** On this small 4-module repository without `~/.gradle` caching, Gradle 9.7.1 distribution download + dependency resolution accounts for ~`35s` of fixed overhead. Task compilation dropped completely to **`0 executed / 6 UP-TO-DATE`** (restored in **`620 ms`** warm Cloud Run) and **`5/5 FROM-CACHE`** via unmodified `HttpBuildCache`. For scale wall-clock speedups on 20–25 module projects (`+61.7%` to `+69.6%` faster than cold), see [ABR-13 Scale Benchmarks](abr-13-projectgenerator-scale-benchmarks.md).

## Real-World Bugs Caught & Fixed During the Live Trial

Running against real GCP Cloud Run, GCS, Secret Manager, and GitHub Actions surfaced 6 production issues that unit tests alone did not catch — all fixed and merged on `main`:

1. **Cloud Run v2 `deletion_protection = false` ([PR #52](https://github.com/cdsap/agent-build-reuse/pull/52)):** `hashicorp/google` v6 defaults `deletion_protection = true`, blocking `teardown-gcp.sh` (`terraform destroy`). Setting `deletion_protection = false` enabled clean 25-resource teardown.
2. **External `/healthz` intercepted by Google Front End ([PR #52](https://github.com/cdsap/agent-build-reuse/pull/52)):** Cloud Run's GFE returns a Google 404 HTML page for external `/healthz` requests (while internal startup probes work). Added `/v1/health` and `/health` in [`cli/internal/server/server.go`](../../cli/internal/server/server.go).
3. **Terraform auth & IAM propagation in deploy/teardown scripts ([PR #52](https://github.com/cdsap/agent-build-reuse/pull/52)):** Auto-derived `GOOGLE_OAUTH_ACCESS_TOKEN` from `gcloud auth print-access-token` when ADC isn't configured, and added a 15s IAM propagation wait before creating the Cloud Run service.
4. **JVM/Kotlin inner-class `$` filenames rejected on restore ([PR #53](https://github.com/cdsap/agent-build-reuse/pull/53)):** Go's `model.RequireValidLogicalPath` rejected `$` in compiled `.class` files (`Foo$Companion.class`, `Model$$serializer.class`), declining all 4 `*/build` archives on the first run. Aligned Go path validation with Kotlin's `Identifiers.requireValidLogicalPath`.
5. **Gradle 9.7.1 `fileChanges/last-build.bin` without `.lock` sidecar ([PR #53](https://github.com/cdsap/agent-build-reuse/pull/53)):** Gradle writes `fileChanges/last-build.bin` as a marker file without a PersistentCache `.lock` header; updated `ValidateHistoryRoot` to allow `last-build.bin` while keeping strict `.lock` verification for all PersistentCache `.bin` files.
6. **Restore diagnostics & `pipefail` on 0 executed tasks ([PR #53](https://github.com/cdsap/agent-build-reuse/pull/53), [PR #54](https://github.com/cdsap/agent-build-reuse/pull/54)):** Logged `CI restore declined: ...` in `agent-build-reuse restore` and guarded `grep -Ev` counters in `gcp-e2e-trial.yml` when `0` tasks execute.

---

## Round 2: Batched CAS Transport, Keyless GitHub OIDC & `/v1/metrics`

- **Ephemeral Stack:** `abr-trial2-6c5062` (`cache-node` / `us-central1`), deployed cleanly in **one shot** (`2m27s`) via `./scripts/deploy-gcp.sh --project cache-node --repo cdsap/agent-build-reuse --env trial2 --region us-central1 --oidc` and torn down cleanly via `./scripts/teardown-gcp.sh` (`25 resources destroyed`, zero orphaned resources).
- **All-Green 5/5 Live Run:** [GitHub Actions Run `48967439507`](https://github.com/cdsap/agent-build-reuse/actions/runs/48967439507) (`transport=cas`, `ABR_OIDC_ENABLED=true`, `ABR_OIDC_AUDIENCE=agent-build-reuse`).

### Verified Round 2 Results (Run `48967439507`)

| Job | Mode & Auth | Measured Timings | Task Outcomes / Assertions |
| --- | --- | --- | --- |
| `ci-cold-baseline` | Fresh runner, `--no-build-cache` | `1m11s` | `6 executed` |
| `remote-dev-agent` | `--transport cas` (`PRODUCER_WRITE` + `PROMOTER_BIND`) | `1m03s` build + `68.4s` 1st CAS capture (`507` blobs, `4.84 MB`) + **`12.8s`** 2nd CAS capture (**`uploadedBlobs=0`**, **`dedupBlobs=507`**, `0 B` uploaded) | 100% `POST /cas/missing` deduplication verified; published & bound `cp-04e1f17a69c62458` |
| `ci-consumer-http-cache` | Cross-path unmodified Gradle `HttpBuildCache` (`CI_READ` Basic Auth) | **`36s`** | `1 executed / 5 FROM-CACHE` (`43` cache hits from GCS) |
| `ci-consumer-restore` | Static `CI_READ` token + reusable Composite Action (`--no-build-cache`) | `52.3s` CAS restore + `46s` Gradle | **`0 executed / 6 UP-TO-DATE`**; write blocked (`HTTP 403`) |
| `ci-consumer-oidc-keyless` | **Keyless RS256 GitHub Actions OIDC JWT** (`id-token: write`, **zero static CI secret**) | `61.8s` CAS restore + `47s` Gradle | `/v1/health` → `{"status":"ok"}`; write blocked (`HTTP 403`); **`0 executed / 6 UP-TO-DATE`**; `/v1/metrics` assertions passed |

### Live Cloud Run `/v1/metrics` Snapshot (Run `48967439507`)

```json
{
  "blobUploads": 525,
  "blobHits": 1032,
  "blobMisses": 0,
  "blobBytesUploaded": 5151127,
  "blobBytesDownloaded": 9993320,
  "casMissingQueries": 2,
  "casMissingHits": 507,
  "casMissingMisses": 507,
  "cacheUploads": 43,
  "cacheHits": 43,
  "cacheMisses": 43,
  "cacheBytesUploaded": 2477672,
  "cacheBytesDownloaded": 2477672,
  "checkpointPublishes": 1,
  "checkpointReads": 2,
  "bindingWrites": 1,
  "bindingReads": 2,
  "authFailures": 0,
  "oidcAuthSuccesses": 520
}
```

### Round 2 Performance Insight (`archive` vs Sequential `cas`)

Comparing Round 1 (`transport=archive`: **9** ZIP blobs) against Round 2 (`transport=cas`: **507** individual file blobs) over live GitHub Actions → Cloud Run → GCS WAN latency highlights a clear optimization opportunity:
- `archive` mode restored all 9 artifacts in **`0.62s`** (1.41s capture), whereas `cas` mode currently executes 507 blob `PUT`/`GET` requests and 507 server-side GCS `ExistsObject` calls **sequentially** (`68.4s` cold upload, `12.8s` dedup query, `52.3s`–`61.8s` restore) and re-verifies RS256 OIDC JWT signatures on every request (`oidcAuthSuccesses=520`).
- **Next optimization target:** Add bounded goroutine worker pools (e.g. `16` concurrent workers) to `ContentAddressedAdapter` (`cas.go`) and `handleCas` (`/cas/missing`), plus short-lived verified-JWT caching in `GitHubOIDCVerifier` (`oidc.go`), to bring `cas` WAN latency into the low single-digit seconds while retaining 100% file-level deduplication.

---

## Round 3: Concurrent 16-Worker CAS Pools + HTTP/2 Pooling + OIDC Verified-JWT Cache

- **PR:** [PR #64](https://github.com/cdsap/agent-build-reuse/pull/64) (`87e7b66`)
- **Ephemeral Stack:** `abr-trial3-905399` (`cache-node` / `us-central1`), deployed in one shot (`2m53s`) via `./scripts/deploy-gcp.sh --env trial3 --oidc` and torn down cleanly (`25 resources destroyed`, `1m26s`).
- **All-Green 5/5 Live Run:** [GitHub Actions Run `48971664143`](https://github.com/cdsap/agent-build-reuse/actions/runs/48971664143) (`transport=cas`).

### Before vs. After WAN Latency (507 CAS File Blobs, 713 Files, 5.57 MB)

| Operation | Round 2 (Sequential) | Round 3 (16 Workers + HTTP/2 + OIDC Cache) | Speedup |
| --- | ---: | ---: | ---: |
| 1st CAS capture (`507` blobs uploaded to Cloud Run + GCS) | `68,409 ms` | **`6,400 ms`** | **10.7x faster** |
| 2nd CAS dedup capture (`POST /cas/missing`, `0` uploaded / `507` dedup) | `12,782 ms` | **`2,431 ms`** | **5.3x faster** |
| Static-token CI CAS restore (`507` blobs + `9` manifests) | `52,310 ms` | **`8,352 ms`** | **6.3x faster** |
| Keyless GitHub OIDC JWT CAS restore (`520` OIDC requests) | `61,767 ms` | **`8,267 ms`** | **7.5x faster** (`0 ms` OIDC overhead) |

All 5 jobs passed green (`0 EXECUTED / 6 UP-TO-DATE` on both static and keyless OIDC restore jobs; `1 EXECUTED / 5 FROM-CACHE` in `37s` on standard `HttpBuildCache`; `/v1/metrics` matched exact counters: `blobUploads=525`, `blobHits=1032`, `casMissingQueries=2`, `casMissingHits=507`, `oidcAuthSuccesses=520`, `authFailures=0`).

---

## Round 4: 120-Module `cdsap/ProjectGenerator` Scale E2E (`archive` vs `cas`, Keyless OIDC)

- **PR & Workflow:** [PR #65](https://github.com/cdsap/agent-build-reuse/pull/65) (`78708ee`), workflow [`.github/workflows/gcp-e2e-120m.yml`](../../.github/workflows/gcp-e2e-120m.yml)
- **Generated Project:** [`cdsap/ProjectGenerator`](https://github.com/cdsap/ProjectGenerator) `v0.7.3` (`--type jvm --shape rhombus --layers 5 --modules 120 --classes-module 10 --di none --gradle gradle_9_7_1`) → **`122` module directories** (`120` subprojects + `build-logic/convention` + app/root), **`129` captured state artifacts**, **`14,756` files** (`77.2 MB` uncompressed), **`489` Gradle tasks** (`assemble`), Temurin JDK `23`, fresh `ubuntu-latest` runners (`--no-daemon --no-configuration-cache`).
- **Ephemeral Stack:** `abr-pg120-2592fb` (`cache-node` / `us-central1`, `ABR_OIDC_ENABLED=true`, `ABR_OIDC_AUDIENCE=agent-build-reuse`), deployed in one shot (`2m35s`) via `./scripts/deploy-gcp.sh --env pg120 --oidc` and torn down cleanly (`25 resources destroyed`, `2m09s`, zero orphaned buckets/services).
- **All-Green 5/5 Live Runs:**
  - **Run 1 (`transport=archive`):** [GitHub Actions Run `49061073608`](https://github.com/cdsap/agent-build-reuse/actions/runs/49061073608)
  - **Run 2 (`transport=cas`):** [GitHub Actions Run `49061987789`](https://github.com/cdsap/agent-build-reuse/actions/runs/49061987789)

### Verified 120-Module End-to-End Comparison (Cloud Run + GCS + GitHub Actions)

| Mode / Transport | Run | Capture + Upload + Sign + Bind | Keyless OIDC WAN Restore | Gradle Build (`assemble`) | Total CI Time | Task Outcomes | GCS Footprint |
| --- | --- | ---: | ---: | ---: | ---: | --- | ---: |
| **Cold CI (`--no-build-cache`)** | `49061073608` / `49061987789` | — | — | `127.2 s` / `101.2 s` | `127.2 s` / `101.2 s` | `369 EX / 121 UTD` | — |
| **Warm GCS `HttpBuildCache`** (different path, read-only Basic Auth) | `49061073608` / `49061987789` | pushed during agent build | — | `109.7 s` / `100.9 s` | `109.7 s` / `100.9 s` | `246 EX / 122 FROM-CACHE` | `6.35 MB` (`521` cache entries) |
| **Keyless OIDC Checkpoint (`transport=archive`, 129 ZIPs, 16 workers)** | [`49061073608`](https://github.com/cdsap/agent-build-reuse/actions/runs/49061073608) | **`2.75 s`** (`14.49 MB` ZIPs) | **`2.54 s`** (`129` ZIPs / `14,756` files) | **`78.9 s`** (`--no-build-cache`) | **`81.4 s`** (**-36.0%** vs cold, **-25.8%** vs HTTP cache) | **`0 EX / 489 UTD`** | **`20.9 MB`** (`895` objects incl. HTTP cache) |
| **Keyless OIDC Checkpoint (`transport=cas`, 6,868 unique blobs, 32 workers)** | [`49061987789`](https://github.com/cdsap/agent-build-reuse/actions/runs/49061987789) | `29.3 s` (1st) / **`7.38 s`** (2nd dedup: `0` uploaded / `6,868` dedup) | `35.0 s` (`6,868` blobs + `129` manifests) | **`71.4 s`** (`--no-build-cache`) | `106.4 s` | **`0 EX / 489 UTD`** | `81.8 MB` cumulative (`+60.9 MB` raw CAS blobs) |

### Live Cloud Run `/v1/metrics` Snapshots (120 Modules)

- **After Run 1 (`transport=archive`):**
  `blobUploads=129`, `blobHits=129`, `blobMisses=0`, `blobBytesUploaded=14487057`, `blobBytesDownloaded=14487057`, `cacheUploads=521`, `cacheHits=521`, `cacheBytesUploaded=6353603`, `checkpointPublishes=1`, `checkpointReads=1`, `bindingWrites=1`, `bindingReads=1`, `oidcAuthSuccesses=133`, `authFailures=0`.
- **Cumulative After Run 2 (`transport=cas`):**
  `blobUploads=7255`, `blobHits=7126`, `blobMisses=0`, `blobBytesUploaded=74438689`, `blobBytesDownloaded=71257617`, `casMissingQueries=2`, `casMissingMisses=6868`, `casMissingHits=6868`, `cacheUploads=972`, `cacheHits=1112`, `checkpointPublishes=2`, `checkpointReads=2`, `bindingWrites=2`, `bindingReads=2`, `oidcAuthSuccesses=7134`, `authFailures=0`.

### Scale Takeaways at 120 Modules (`14,756` Files)

1. **`transport=archive` dominates cold ephemeral CI runners at scale:** With 16-worker concurrent ZIP packing/uploading/downloading, all **129 artifacts (`14,756` files, `77.2 MB` → `14.5 MB` compressed)** captured in **`2.75 s`** and restored over WAN via keyless GitHub OIDC in **`2.54 s`**, delivering **`0 EXECUTED / 489 UP-TO-DATE`** (**36.0% faster** than Cold CI and **25.8% faster** than warm GCS `HttpBuildCache`, even on a fresh runner with empty `~/.gradle`).
2. **`transport=cas` delivers massive file-level deduplication, but raw per-file WAN restore pays an RTT/compression penalty on cold runners:** `14,756` files collapsed into `6,868` unique blobs on the very first capture (`53.5%` intra-project file dedup, `77.2 MB → 53.6 MB`) and achieved **100% deduplication (`uploadedBlobs=0`, `0 B` uploaded in `7.38 s`)** on the 2nd capture. However, fetching `6,868` uncompressed individual blobs over WAN on a fresh runner with no local blob cache took `35.0 s` vs **`2.54 s`** for `129` compressed ZIPs (**13.8× faster** in `archive` mode).
3. **Production transport recommendation:** Default to `--transport archive` for ephemeral cloud CI runners (fastest WAN restore & smallest GCS footprint); use `--transport cas` when producers push frequent incremental deltas or when persistent/self-hosted runners maintain a warm local CAS blob cache.
4. **Zero-secret OIDC held up cleanly at 7,134 requests:** Cloud Run's bounded SHA-256 verified-JWT cache authenticated `7,134` keyless GitHub Actions OIDC requests across both runs with **`0` auth failures** and enforced **`HTTP 403`** on write attempts.
