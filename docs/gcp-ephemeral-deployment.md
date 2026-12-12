# Ephemeral GCP Deployment Guide (Cloud Run + GCS + Terraform)

This guide walks through deploying a self-contained, scale-to-zero **Cloud Run HTTP server** (`agent-build-reuse-server`) backed by an ephemeral **GCS bucket** with automatic object TTL, scoped bearer tokens (`PRODUCER_WRITE` vs `CI_READ`), and HMAC-SHA256 manifest signing — testing a real **remote development agent → GitHub Actions** workflow, and tearing everything down cleanly afterward.

For full Terraform variable/output details, see [`infra/terraform/gcp/README.md`](../infra/terraform/gcp/README.md). For CLI & server API details, see [`cli/README.md`](../cli/README.md).

## Architecture

```text
Remote Dev Agent (Linux /workspace/<repo>)
   │  Bearer ABR_PRODUCER_TOKEN (PRODUCER_WRITE + PROMOTER_BIND)
   │  1) agent-build-reuse project-state capture --quiesce --remote $ABR_SERVER_URL --publish-checkpoint --bind-commit HEAD
   │  2) agent-build-reuse checkpoint promote --target-cache $ABR_SERVER_URL/cache/
   ▼
Cloud Run: agent-build-reuse-server (Go static binary, scales to 0)
   ├── /v1/repos/{repoKey}/{ns}/{blobs,cas/missing,checkpoints,bindings}
   ├── /cache/{nativeKey}  (scoped Gradle HTTP Build Cache)
   └── GCS Bucket: gs://abr-<env>-<hex>-cache (7-day TTL, force_destroy=true)
   ▲
   │  Bearer ABR_CI_READ_TOKEN (CI_READ ONLY — 403 on all writes)
   │  HMAC-SHA256 verified via ABR_SIGNING_SECRET
GitHub Actions Runner (Linux /workspace/<repo>)
   └── agent-build-reuse restore --remote $ABR_SERVER_URL --commit $GITHUB_SHA
```

## 1. Prerequisites

- [`terraform`](https://developer.hashicorp.com/terraform/install) `>= 1.6`
- [`gcloud`](https://cloud.google.com/sdk/docs/install) authenticated (`gcloud auth login` and `gcloud auth application-default login`)
- A GCP project with billing enabled (Cloud Build, Artifact Registry, Cloud Run, Secret Manager, and GCS APIs are enabled automatically by Terraform)

## 2. Deploy the Ephemeral Stack

```bash
./scripts/deploy-gcp.sh \
  --project "<YOUR_GCP_PROJECT_ID>" \
  --repo "<OWNER>/<TARGET_REPO>" \
  --env "test1" \
  --region "us-central1"
```

What this creates via [`infra/terraform/gcp/`](../infra/terraform/gcp/main.tf):
- Ephemeral GCS bucket (`uniform_bucket_level_access = true`, `public_access_prevention = enforced`, `7`-day auto-delete lifecycle, `force_destroy = true`)
- Artifact Registry Docker repository (builds [`cli/Dockerfile.server`](../cli/Dockerfile.server) remotely via Cloud Build — no local Docker needed)
- Least-privilege Cloud Run runtime Service Account (`roles/storage.objectAdmin` scoped strictly to that single bucket)
- Auto-generated `producer_token`, `ci_read_token`, and `signing_secret` stored in GCP Secret Manager
- Scale-to-zero Cloud Run v2 service (`min_instance_count = 0`, `512Mi`)

Verify health:

```bash
curl -fsS "$(terraform -chdir=infra/terraform/gcp output -raw cloud_run_url)/v1/health"
# {"status":"ok"}
```

## 3. Configure Remote Dev Agent & GitHub Actions

Retrieve the generated endpoints and tokens from Terraform:

```bash
export ABR_SERVER_URL="$(terraform -chdir=infra/terraform/gcp output -raw cloud_run_url)"
export ABR_PRODUCER_TOKEN="$(terraform -chdir=infra/terraform/gcp output -raw producer_token)"
export ABR_CI_READ_TOKEN="$(terraform -chdir=infra/terraform/gcp output -raw ci_read_token)"
export ABR_SIGNING_SECRET="$(terraform -chdir=infra/terraform/gcp output -raw signing_secret)"
```

Add to your target GitHub repository (`Settings → Secrets and variables → Actions`):
- **Repository Variable:** `ABR_SERVER_URL`
- **Repository Secrets:** `ABR_CI_READ_TOKEN`, `ABR_SIGNING_SECRET`

### Optional: Wire Native Gradle HTTP Build Cache to Cloud Run

In your target repository's `settings.gradle.kts`, you can point Gradle's standard `HttpBuildCache` directly at `$ABR_SERVER_URL/cache/` (read-only on CI via `ABR_CI_READ_TOKEN`, read-write during promotion via `ABR_PRODUCER_TOKEN`):

```kotlin
buildCache {
    remote<HttpBuildCache> {
        val serverUrl = System.getenv("ABR_SERVER_URL")
        val token = System.getenv("AGENT_BUILD_REUSE_CI_TOKEN") ?: System.getenv("ABR_PRODUCER_TOKEN")
        isEnabled = !serverUrl.isNullOrBlank() && !token.isNullOrBlank()
        if (isEnabled) {
            url = uri("${serverUrl!!.trimEnd('/')}/cache/")
            isPush = System.getenv("ABR_CACHE_PUSH") == "true"
            credentials {
                username = "abr"
                password = token
            }
        }
    }
}
```

> **Tip:** When testing **same-path `incremental-experimental`** (`E_same` in [ABR-13](benchmarks/abr-13-projectgenerator-scale-benchmarks.md)), you don't need any `settings.gradle.kts` changes at all — restoring outputs + `.gradle/` execution history from Cloud Run alone achieved `0 EXECUTED / 402 UP-TO-DATE` and **+69.3% faster than cold** on the 20-module Linux Android benchmark.

### On the Remote Dev Agent (Linux `x86_64`, checked out at `/workspace/<repo>`)

```bash
# Build the native Go CLI once (or copy prebuilt linux/amd64 binary)
(cd /path/to/agent-build-reuse/cli && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o /usr/local/bin/agent-build-reuse ./cmd/agent-build-reuse)

# 1. Run your agent Gradle build & commit final changes inside /workspace/<repo>
cd /workspace/<repo>
./gradlew assemble
git commit -am "Agent change"

# 2. Quiesce Gradle daemon, upload outputs + incremental history, publish HMAC-signed checkpoint & bind HEAD
agent-build-reuse project-state capture \
  --repo "<OWNER>/<TARGET_REPO>" \
  --profile incremental-experimental \
  --quiesce \
  --gradle-version "9.7.1" \
  --java-major "21" \
  --java-vendor "Temurin" \
  --os-family "linux" \
  --os-arch "amd64" \
  --path app/build \
  --path .gradle/9.7.1/executionHistory \
  --path .gradle/9.7.1/fileHashes \
  --path .gradle/9.7.1/fileChanges \
  --path .gradle/9.7.1/checksums \
  --path .gradle/buildOutputCleanup \
  --remote "$ABR_SERVER_URL" \
  --token "$ABR_PRODUCER_TOKEN" \
  --signing-secret "$ABR_SIGNING_SECRET" \
  --publish-checkpoint \
  --bind-commit HEAD

# 3. Push commit -> GitHub Actions restores from Cloud Run + GCS before Gradle runs
git push
```

See [`docs/examples/github-actions-gcp-cloudrun.yml`](examples/github-actions-gcp-cloudrun.yml) or use the reusable GitHub Composite Action directly (downloads & SHA-256-verifies a prebuilt static release binary when `cli-version` is set — no Go toolchain needed):

```yaml
- name: Restore verified build checkpoint
  uses: cdsap/agent-build-reuse/.github/actions/restore-checkpoint@main
  with:
    server-url: ${{ vars.ABR_SERVER_URL }}
    ci-read-token: ${{ secrets.ABR_CI_READ_TOKEN }}
    signing-secret: ${{ secrets.ABR_SIGNING_SECRET }}
    cli-version: latest
    profile: outputs-only
```

> **Tip:** Pass `--transport cas` to `project-state capture` to use single-round-trip `POST /cas/missing` file-level deduplication across repeated agent commits; `agent-build-reuse restore` auto-detects both `archive` and `cas` checkpoints transparently.

## 4. Verifying & Troubleshooting in GitHub Actions

Check the `Restore verified checkpoint` step output:
- **`restored=true ... reason=RESTORED_OK`**: Checkpoint verified (exact Git tree + HMAC-SHA256 signature + matching OS/JDK/Gradle/workspace path) and unpacked before Gradle starts; Gradle should report `UP-TO-DATE` tasks.
- **`reason=WORKSPACE_PATH_MISMATCH_SKIPPED_BEFORE_DOWNLOAD`**: Checkout path on CI differed from the remote dev agent; zero blobs were downloaded and CI fell back cleanly to normal Gradle. Ensure both environments use `/workspace/<repo>`.
- **`DAEMON_NOT_QUIESCED` on producer capture**: A Gradle daemon still held `.gradle/.../*.lock`; pass `--quiesce` (runs `./gradlew --stop`) before capturing.
- **`reason=SYNTHETIC_MERGE_TREE_MISMATCH`**: On pull requests, GitHub Actions checked out a synthetic merge commit whose tree differs from the commit pushed by the agent; CI safely skips restore rather than risking stale state.

## 5. Tear Everything Down Cleanly

When you finish testing, destroy the Cloud Run service, GCS bucket (including all cached blobs), Secret Manager secrets, Artifact Registry repo, and Service Account in one command:

```bash
./scripts/teardown-gcp.sh \
  --project "<YOUR_GCP_PROJECT_ID>" \
  --repo "<OWNER>/<TARGET_REPO>" \
  --env "test1" \
  --region "us-central1"
```
