# Serverless Direct-Bucket Backends (`gs://` & `s3://` — Zero Cloud Run)

When your team already has a Google Cloud Storage (GCS) bucket, Amazon S3 bucket, Cloudflare R2 bucket, or MinIO instance with IAM/OIDC permissions, you can point `agent-build-reuse` **directly at the bucket** without deploying `agent-build-reuse-server` on Cloud Run:

- **Zero server to deploy or scale** (zero cold-start latency, zero proxy request-size limits)
- **100% storage-format compatible** with `agent-build-reuse-server` (identical `blobs/sha256/...`, `manifests/v1/...`, and `bindings/v1/...` keys + `.sig` HMAC-SHA256 verification)
- **Pure Go stdlib** (zero external AWS/GCP SDK dependencies)

## Google Cloud Storage (`gs://`)

Auth resolves automatically in order: `--token` / `AGENT_BUILD_REUSE_*_TOKEN`, `GCP_ACCESS_TOKEN`, `GOOGLE_OAUTH_ACCESS_TOKEN`, or the GCE/Cloud Run metadata server.

```bash
# On remote coding agent (after `gcloud auth print-access-token` or workload identity)
export GOOGLE_OAUTH_ACCESS_TOKEN="$(gcloud auth print-access-token)"
agent-build-reuse project-state capture \
  --repo my-org/my-app --profile incremental-experimental --quiesce \
  --auto-discover-gradle --bundle-shards 16 \
  --remote gs://my-abr-bucket/prefix \
  --signing-secret "$ABR_SIGNING_SECRET" \
  --publish-checkpoint --bind-commit HEAD
```

In GitHub Actions, pair with `google-github-actions/auth@v2` (`token_format: access_token`, read-only `roles/storage.objectViewer` IAM role):

```yaml
- id: auth
  uses: google-github-actions/auth@v2
  with:
    workload_identity_provider: ${{ vars.GCP_WIF_PROVIDER }}
    service_account: ${{ vars.GCP_CI_READER_SA }}
    token_format: access_token

- run: |
    GOOGLE_OAUTH_ACCESS_TOKEN="${{ steps.auth.outputs.access_token }}" \
    agent-build-reuse restore \
      --repo "${{ github.repository }}" --commit "${{ github.sha }}" \
      --fallback-ancestors 5 --profile incremental-experimental --allow-experimental-history \
      --remote gs://my-abr-bucket/prefix \
      --signing-secret "${{ secrets.ABR_SIGNING_SECRET }}"
```

## Amazon S3, Cloudflare R2 & MinIO (`s3://`)

Uses pure-Go AWS Signature Version 4 (`AWS4-HMAC-SHA256`) with standard AWS environment variables:

- `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, optional `AWS_SESSION_TOKEN` (from `aws-actions/configure-aws-credentials@v4` OIDC!)
- `AWS_REGION` (or `AWS_DEFAULT_REGION`, default `us-east-1`)
- Optional `AWS_ENDPOINT_URL_S3` / `AWS_ENDPOINT_URL` for Cloudflare R2, MinIO, or LocalStack

```bash
# AWS S3 (or Cloudflare R2 via AWS_ENDPOINT_URL_S3=https://<account>.r2.cloudflarestorage.com)
agent-build-reuse project-state capture \
  --repo my-org/my-app --profile incremental-experimental --quiesce \
  --auto-discover-gradle --bundle-shards 16 \
  --remote s3://my-abr-bucket/prefix \
  --signing-secret "$ABR_SIGNING_SECRET" \
  --publish-checkpoint --bind-commit HEAD
```


## Verified Live Serverless Direct `gs://` + Ed25519 Zero-Secret WAN E2E (`v0.5.0`)

Validated directly against an ephemeral Google Cloud Storage bucket (`us-central1`, **zero Cloud Run server**, pure-Go JSON API client) using asymmetric **Ed25519** signing (`agent-build-reuse keygen`):

- **Workload:** 25-module SwiftPM project (`301` `.swift` files, `2,144` captured output files, `26.1 MB → 9.66 MB` across 16 parallel shards).
- **Producer (coding agent):** Signed directly to `gs://<ephemeral-bucket>/v050` with `--signing-private-key ed25519-priv:...` (`9.86 s` WAN capture & upload).
- **CI Consumer (fresh `git clone`, zero secrets):** Restored directly from `gs://` using **only `--signing-public-key ed25519-pub:...`** → **`11.15 s` total** (`7.94 s` cross-WAN restore + **`3.21 s`** `swift build`, verified executable output `30025`) vs **`23.11 s`** clean (`2.1×` faster).
- **Fail-closed security check:** Restoring with a mismatched Ed25519 public key cleanly rejected the checkpoint (`restored=false`, `failed manifest signature verification`, `fallback=true`).
