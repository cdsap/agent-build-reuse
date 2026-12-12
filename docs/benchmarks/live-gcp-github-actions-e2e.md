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
