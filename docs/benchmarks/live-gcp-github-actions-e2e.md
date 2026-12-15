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

---

## Round 5: 120-Module & 200-Module Scale Validation (`gradle/actions/setup-gradle@v6`, Sharded Bundles, Batched Gzip CAS, `v0.1.0` Prebuilt CLI & PR Merge Incremental Fallback)

- **Shipped Scale & DX PRs:** [PR #80](https://github.com/cdsap/agent-build-reuse/pull/80) (`ABR-37` same-FS staging + parallel I/O), [PR #81](https://github.com/cdsap/agent-build-reuse/pull/81) (`ABR-36` streaming & bounded RAM), [PR #82](https://github.com/cdsap/agent-build-reuse/pull/82) (`ABR-41` retries + chunked `/cas/missing` + immutable blob presence cache), [PR #83](https://github.com/cdsap/agent-build-reuse/pull/83) (`ABR-34` `--auto-discover-gradle`), [PR #84](https://github.com/cdsap/agent-build-reuse/pull/84) (`ABR-39` `--path-prefix`), [PR #85](https://github.com/cdsap/agent-build-reuse/pull/85) (`ABR-30` PR merge-commit ancestor fallback), [PR #86](https://github.com/cdsap/agent-build-reuse/pull/86) (`ABR-32` batched gzip `POST /cas/batch-put` & `/cas/batch-get`), [PR #87](https://github.com/cdsap/agent-build-reuse/pull/87) (`ABR-33` `--local-cas-dir`), [PR #88](https://github.com/cdsap/agent-build-reuse/pull/88) (`ABR-38` `--bundle-shards`), [PR #89](https://github.com/cdsap/agent-build-reuse/pull/89) (`ABR-40` GCS V4 Signed URL bypass), [PR #90](https://github.com/cdsap/agent-build-reuse/pull/90) (`ABR-29`/`ABR-31`/`ABR-35` Node 24 actions + `setup-gradle@v6` 3-way benchmark + PR merge incremental job), and Release [`v0.1.0`](https://github.com/cdsap/agent-build-reuse/releases/tag/v0.1.0) ([Run `49186626773`](https://github.com/cdsap/agent-build-reuse/actions/runs/49186626773)).
- **Ephemeral Stack:** `abr-pg120v2-494c02` (`cache-node` / `us-central1`, `ABR_OIDC_ENABLED=true`), deployed in one shot (`2m41s`) via `./scripts/deploy-gcp.sh --env pg120v2 --oidc` and torn down cleanly (zero orphaned Cloud Run services or GCS buckets).
- **Zero-Go CI Consumer Setup:** All CI consumer jobs downloaded the verified static `v0.1.0` Linux binary directly via `cli-version: v0.1.0` (skipping `actions/setup-go` completely) and ran on the exact same pre-warmed official `gradle/actions/setup-gradle@v6` dependency cache (`local { isEnabled = false }` on producer so only wrapper + dependency JARs were cached).
- **All-Green 24/24 Live Jobs (6/6 across all 4 runs):**
  - **120m Sharded Archive (`--bundle-shards 16`):** [Run `49187575591`](https://github.com/cdsap/agent-build-reuse/actions/runs/49187575591)
  - **120m Batched Gzip CAS (`POST /cas/batch-put` + `/cas/batch-get`):** [Run `49188353845`](https://github.com/cdsap/agent-build-reuse/actions/runs/49188353845)
  - **200m Sharded Archive (`--bundle-shards 16`):** [Run `49189187193`](https://github.com/cdsap/agent-build-reuse/actions/runs/49189187193)
  - **200m Batched Gzip CAS (`POST /cas/batch-put` + `/cas/batch-get`):** [Run `49190886797`](https://github.com/cdsap/agent-build-reuse/actions/runs/49190886797)

### Verified 3-Way `setup-gradle@v6` Comparison + PR Merge-Commit Incremental (120 & 200 Modules)

| Scale & Transport | Run | Clean (`setup-gradle`, `--no-build-cache`) | Warm GCS `HttpBuildCache` (`setup-gradle`) | ABR Keyless OIDC Restore + Gradle (`setup-gradle`) | WAN Capture / Restore | PR Merge +1 Edit (`ANCESTOR_FALLBACK`) |
| --- | --- | ---: | ---: | ---: | --- | --- |
| **120m Sharded Archive** (`122` dirs, `14,757` files, `77.3 MB → 14.5 MB`, `23` artifacts) | [`49187575591`](https://github.com/cdsap/agent-build-reuse/actions/runs/49187575591) | `67.0 s` (`368 EX / 121 UTD`) | `42.5 s` (`246 EX / 122 FC`) | **`26.0 s`** (**-61.1%** vs Clean, **-38.7%** vs HTTP cache; **`0 EX / 489 UTD`**) | **`2.69 s`** capture / **`0.92 s`** restore | **`31.0 s`** (`2.74 s` restore + `28.3 s` Gradle; **`10 EX / 479 UTD`**) |
| **120m Batched Gzip CAS** (`14,754` files → `6,868` unique blobs, `28` batch PUTs / `27` batch GETs) | [`49188353845`](https://github.com/cdsap/agent-build-reuse/actions/runs/49188353845) | `77.1 s` (`368 EX / 121 UTD`) | `63.5 s` (`246 EX / 122 FC`) | **`52.3 s`** (**-32.2%** vs Clean, **-17.6%** vs HTTP cache; **`0 EX / 489 UTD`**) | `10.5 s` 1st / **`0.85 s`** 2nd dedup / **`6.35 s`** restore | **`58.4 s`** (`6.32 s` restore + `52.1 s` Gradle; **`13 EX / 476 UTD`**) |
| **200m Sharded Archive** (`202` dirs, `24,434` files, `128.3 MB → 24.3 MB`, `23` artifacts) | [`49189187193`](https://github.com/cdsap/agent-build-reuse/actions/runs/49189187193) | `106.6 s` (`608 EX / 201 UTD`) | `109.8 s` (`406 EX / 202 FC`) | **`46.9 s`** (**-56.0%** vs Clean, **-57.3%** vs HTTP cache; **`0 EX / 809 UTD`**) | **`2.76 s`** capture / **`1.97 s`** restore | **`79.1 s`** (`2.58 s` restore + `76.5 s` Gradle; **`16 EX / 793 UTD`**) |
| **200m Batched Gzip CAS** (`24,434` files → `11,093` unique blobs, `3,229` cross-run dedup) | [`49190886797`](https://github.com/cdsap/agent-build-reuse/actions/runs/49190886797) | `122.8 s` (`608 EX / 201 UTD`) | `97.6 s` (`406 EX / 202 FC`) | **`77.9 s`** (**-36.6%** vs Clean, **-20.2%** vs HTTP cache; **`0 EX / 809 UTD`**) | `13.5 s` 1st / **`1.73 s`** 2nd dedup / **`10.6 s`** restore | **`76.0 s`** (`19.7 s` restore + `56.3 s` Gradle; **`15 EX / 794 UTD`**) |

### Round 4 vs. Round 5 Optimization Impact (120 Modules, Same Cloud Run + GCS Tier)

| Metric | Round 4 (Before) | Round 5 (After ABR-29..41) | Improvement |
| --- | ---: | ---: | ---: |
| 120m Archive WAN Restore (`14,757` files) | `2,538 ms` (`129` ZIPs) | **`922 ms`** (`16` shards + `7` history, same-FS rename) | **2.75× faster (sub-second!)** |
| 120m Total CI Time (Archive + Gradle) | `81.4 s` (empty `~/.gradle`) | **`26.0 s`** (`setup-gradle@v6`, `-61.1%` vs Clean) | **3.1× faster** |
| 120m CAS 1st Capture (`6,868` blobs) | `29.3 s` (`6,868` PUTs) | **`10.5 s`** (`28` gzip `POST /cas/batch-put`) | **2.8× faster** |
| 120m CAS 2nd Dedup (`6,868` digests, `0` uploaded) | `6,613 ms` | **`845 ms`** (immutable blob presence cache + parallel scan) | **7.8× faster** |
| 120m CAS Keyless OIDC WAN Restore | `35.0 s` (`7,134` OIDC reqs) | **`6.35 s`** (`27` gzip `POST /cas/batch-get`, `216` OIDC reqs) | **5.5× faster (`33×` fewer requests)** |
| 200m Sharded Archive WAN Restore (`24,434` files, `128.3 MB`) | — | **`1.97 s`** (`46.9 s` total vs `106.6 s` Clean / `109.8 s` HTTP Cache) | **-56.0% vs Clean / -57.3% vs HTTP Cache** |

---

## Round 6: Real-World Open-Source Android App (`android/nowinandroid`, `:app:assembleDemoDebug`)

- **Workflow & PRs:** [`.github/workflows/gcp-e2e-nowinandroid.yml`](../../.github/workflows/gcp-e2e-nowinandroid.yml) ([PR #92](https://github.com/cdsap/agent-build-reuse/pull/92), [PR #93](https://github.com/cdsap/agent-build-reuse/pull/93)), **direct GCS V4 Signed `PUT` upload bypass** ([PR #94](https://github.com/cdsap/agent-build-reuse/pull/94), [PR #95](https://github.com/cdsap/agent-build-reuse/pull/95)), **Protobuf/generated `.../build/.../src` policy fix** ([PR #96](https://github.com/cdsap/agent-build-reuse/pull/96)), and Release [`v0.1.2`](https://github.com/cdsap/agent-build-reuse/releases/tag/v0.1.2) ([Run `49281003789`](https://github.com/cdsap/agent-build-reuse/actions/runs/49281003789)).
- **Real-World Target:** [`android/nowinandroid`](https://github.com/android/nowinandroid) pinned at commit `2982e63cb691ad49cd009aab43dc206fee6699c2` (**36 included Android/Kotlin modules + `build-logic`**, Jetpack Compose, Hilt, KSP, Room, Protobuf, AGP, Gradle **`9.7.1`**, Temurin JDK **`21`**, native `org.gradle.configuration-cache=true` + `org.gradle.isolated-projects=true`, **`551` actionable Gradle tasks** for `:app:assembleDemoDebug`).
- **Ephemeral Stack:** `abr-nia1-b9ec6b` (`cache-node` / `us-central1`, `ABR_OIDC_ENABLED=true`, `ABR_DIRECT_GCS_THRESHOLD_BYTES=4194304`, `ABR_SIGNER_SERVICE_ACCOUNT` enabled via IAM `:signBlob`), torn down cleanly with zero orphaned Cloud Run services or GCS buckets.
- **All-Green Live Runs:**
  - **GCP 3-Way + PR Merge (`transport=archive`, `--auto-discover-gradle --bundle-shards 16`, `v0.1.2` CLI):** [GitHub Actions Run `49281471544`](https://github.com/cdsap/agent-build-reuse/actions/runs/49281471544) (`6/6` jobs green)
  - **`setup-gradle@v6` Local Build Cache (`~/.gradle/caches/build-cache-1`, Zero-GCP):** [GitHub Actions Run `49445692942`](https://github.com/cdsap/agent-build-reuse/actions/runs/49445692942) (`4/4` jobs green via [`.github/workflows/ci-setup-gradle-local-cache.yml`](../../.github/workflows/ci-setup-gradle-local-cache.yml), [PR #103](https://github.com/cdsap/agent-build-reuse/pull/103))

### Verified `android/nowinandroid` (`:app:assembleDemoDebug`) Exact-Commit Results (`2982e63...`)

| Scenario (all `ubuntu-latest` + `gradle/actions/setup-gradle@v6`, CC + Isolated Projects native) | Run | Cache / State Restore | Gradle Build | **Total CI Time** | Gradle Actionable Tasks (`551` total) | Storage Footprint | Delta vs Remote / Local Cache |
| --- | --- | ---: | ---: | ---: | --- | --- | --- |
| **Clean CI** (`setup-gradle@v6`, `--no-build-cache`) | [`49281471544`](https://github.com/cdsap/agent-build-reuse/actions/runs/49281471544) / [`49445692942`](https://github.com/cdsap/agent-build-reuse/actions/runs/49445692942) | — | `150.7 s` / `113.3 s` | **`150.7 s` / `113.3 s`** | `551 executed, 0 up-to-date` | — | baseline |
| **Warm Remote `HttpBuildCache`** (Cloud Run + GCS, `local { isEnabled = false }`, Basic Auth) | [`49281471544`](https://github.com/cdsap/agent-build-reuse/actions/runs/49281471544) | `0 s` *(WAN GETs during build)* | `34.4 s` (`34,384 ms`) | **`34.4 s`** | `234 executed, 317 from cache` | `107.95 MiB` (GCS) | remote cache baseline |
| **Warm `setup-gradle@v6` Local Build Cache** (`~/.gradle/caches/build-cache-1` via GH Actions Cache) | [`49445692942`](https://github.com/cdsap/agent-build-reuse/actions/runs/49445692942) | **`3.22 s`** (`3,223 ms` `gradle-build-cache-v2`) | **`27.8 s`** (`27,777 ms`) | **`31.0 s`** (`31,000 ms`) | `234 executed, 317 from cache` | `207 MB` (`2,300` entries in GH Cache) | `-9.9%` vs remote / local baseline |
| **ABR Keyless OIDC Sharded Restore** (`v0.1.2`, 16 shards, direct GCS V4 signed GET/PUT, `--no-build-cache`) | [`49281471544`](https://github.com/cdsap/agent-build-reuse/actions/runs/49281471544) | **`3.02 s`** (`3,024 ms`) | **`22.8 s`** (`22,770 ms`) | **`25.8 s`** (`25,794 ms`) | **`2 executed, 549 up-to-date`** (**99.6% UP-TO-DATE**) | **`84.9 MiB`** (GCS, `23` artifacts) | **`-25.0%`** vs remote / **`-16.8%`** vs local (`-82.9%` vs clean) |

### Apples-to-Apples PR Merge + 1 Kotlin File Edit (`SettingsViewModel.kt` in `:feature:settings:impl`)

| Scenario (synthetic GitHub PR merge commit + 1-line edit in `SettingsViewModel.kt`) | Run | Cache / State Restore | Gradle Build | **Total CI Time** | Gradle Actionable Tasks (`551` total) | Delta |
| --- | --- | ---: | ---: | ---: | --- | --- |
| **Warm `setup-gradle@v6` Local Build Cache** (`~/.gradle/caches/build-cache-1`, `--build-cache`) | [`49445692942`](https://github.com/cdsap/agent-build-reuse/actions/runs/49445692942) | `4.11 s` (`4,107 ms` `gradle-build-cache-v2`) | `55.0 s` (`55,016 ms`) | **`59.1 s`** (`59,123 ms`) | `244 executed, 307 from cache` | baseline |
| **ABR `ANCESTOR_FALLBACK` Incremental** (`--fallback-ancestors 5`, `--no-build-cache`) | [`49281471544`](https://github.com/cdsap/agent-build-reuse/actions/runs/49281471544) | **`3.73 s`** (`3,734 ms`) | **`46.8 s`** (`46,836 ms`) | **`50.6 s`** (`50,570 ms`) | **`19 executed, 532 up-to-date`** (**96.6% UP-TO-DATE**) | **`-14.5%`** vs local cache (`-66.4%` vs clean) |

### Real-World Android Production Insights & Bugs Fixed

1. **Why ABR beats BOTH Remote `HttpBuildCache` (`-25.0%`) and `setup-gradle@v6` Local Build Cache (`-16.8%` exact / `-14.5%` +1 edit):**
   - Both remote `HttpBuildCache` and `setup-gradle@v6`'s local `~/.gradle/caches/build-cache-1` cache hit the exact same **`317/551` cacheable tasks** and re-execute the exact same **`234` non-cacheable Android tasks** (DEX, APK/JAR packaging, resource & manifest merges). Restoring `gradle-build-cache-v2` locally via GitHub Actions Cache avoids WAN per-task GETs (`34.4 s` → `27.8 s` Gradle + `3.22 s` restore = **`31.0 s`**), but still cannot skip those `234` non-cacheable tasks.
   - Stacking `agent-build-reuse` on top of `setup-gradle@v6` turns **`549/551` tasks (`99.6%`) `UP-TO-DATE`** on exact commit (only `:app:validateSigningDemoDebug` and `:app:packageDemoDebug` run for the runner's ephemeral `~/.android/debug.keystore`) and **`532/551` (`96.6%`) `UP-TO-DATE`** after a 1-file Kotlin edit (`50.6 s` vs `59.1 s` local build cache).
   - **Smaller footprint & broader workflow reach:** ABR stores **`84.9 MiB`** in GCS vs `107.95 MiB` (GCS HTTP cache) and **`207 MB`** (`2,300` entries) in GitHub Actions Cache (which consumes the repo's 10 GB GH Actions cache quota). Moreover, `setup-gradle@v6` local build cache only shares **CI-to-CI**, whereas ABR transfers build state from **external remote coding agents → CI**.
2. **Direct GCS V4 Signed `PUT` & `GET` bypass (`PR #94`, `PR #95`):** Android `:app/build` (APK + DEX + merged resources) produced a **71.4 MiB** compressed shard that exceeded Cloud Run's 32 MiB HTTP/1.1 request cap (`413`). Adding `POST /v1/repos/{repo}/{ns}/blobs/sha256/{hex}/upload-url` offloaded both upload (`directUploadUrls=1`) and download (`directRedirects=1`) straight to GCS via IAM `:signBlob` (zero static keys, zero `Authorization` leakage): **23 artifacts (`6,533` files, `205.2 MB → 85.0 MB`)** captured in **`6.57 s`** and restored in **`3.02 s`** while only `13.5 MB` touched Cloud Run.
3. **Protobuf generated `.../build/.../src` restore policy fix (`PR #96`):** Protobuf's `core/datastore-proto/build/extracted-include-protos/main/src` triggered a false-positive `PROTECTED_SOURCE_COLLISION` in `v0.1.1` (declining 1 shard and dropping UTD to `498/551` / `51.0 s`). Restricting source/script root checks to segments before a module's `build/` boundary (while still unconditionally blocking `.git`, `.pem`, `.key`, `.env` everywhere) restored all `23/23` artifacts and dropped total CI time from `51.0 s` to **`25.8 s`** (`549/551 UP-TO-DATE`).
4. **Live `/v1/metrics` (Run `49281471544`):** `blobUploads=22`, `blobHits=23`, `blobMisses=0`, `blobBytesUploaded=13519392`, `blobBytesDownloaded=84952148`, `directUploadUrls=1`, `directRedirects=1`, `oidcAuthSuccesses=27`, `authFailures=0`.
