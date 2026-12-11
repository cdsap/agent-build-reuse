# Ephemeral GCP Deployment Guide (Cloud Run + GCS + Terraform)

This guide deploys a self-contained, scale-to-zero **Cloud Run HTTP server** (`agent-build-reuse-server`) backed by an ephemeral **GCS bucket** with automatic object TTL, scoped bearer tokens (`PRODUCER_WRITE` vs `CI_READ`), and HMAC-SHA256 manifest signing — and tears everything down cleanly with one command.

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
- A GCP project with billing enabled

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
- Artifact Registry Docker repository (builds `cli/Dockerfile.server` remotely via Cloud Build — no local Docker needed)
- Least-privilege Cloud Run runtime Service Account (`roles/storage.objectAdmin` scoped strictly to that single bucket)
- Auto-generated `producer_token`, `ci_read_token`, and `signing_secret` stored in GCP Secret Manager
- Scale-to-zero Cloud Run v2 service (`min_instance_count = 0`, `512Mi`)

## 3. Configure Remote Dev Agent & GitHub Actions

Retrieve the generated endpoints and tokens from Terraform:

```bash
export ABR_SERVER_URL="$(terraform -chdir=infra/terraform/gcp output -raw cloud_run_url)"
export ABR_PRODUCER_TOKEN="$(terraform -chdir=infra/terraform/gcp output -raw producer_token)"
export ABR_CI_READ_TOKEN="$(terraform -chdir=infra/terraform/gcp output -raw ci_read_token)"
export ABR_SIGNING_SECRET="$(terraform -chdir=infra/terraform/gcp output -raw signing_secret)"
```

Set in your target GitHub repository (`Settings → Secrets and variables → Actions`):
- **Variable:** `ABR_SERVER_URL`
- **Secrets:** `ABR_CI_READ_TOKEN`, `ABR_SIGNING_SECRET`

### On the Remote Dev Agent (e.g. checked out at `/workspace/<repo>`)

```bash
# 1. Run your agent Gradle build & commit final changes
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

See [`docs/examples/github-actions-gcp-cloudrun.yml`](examples/github-actions-gcp-cloudrun.yml) for the matching GitHub Actions workflow.

## 4. Tear Everything Down Cleanly

When you finish testing, destroy the Cloud Run service, GCS bucket (including all cached blobs), Secret Manager secrets, Artifact Registry repo, and Service Account in one command:

```bash
./scripts/teardown-gcp.sh \
  --project "<YOUR_GCP_PROJECT_ID>" \
  --repo "<OWNER>/<TARGET_REPO>" \
  --env "test1" \
  --region "us-central1"
```
