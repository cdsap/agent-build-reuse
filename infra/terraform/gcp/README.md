# GCP Ephemeral Terraform Stack (`infra/terraform/gcp/`)

Provisions an isolated, scale-to-zero **Agent Build Reuse** backend on Google Cloud Platform (GCS bucket + Cloud Run v2 server + Artifact Registry + Secret Manager) designed for easy dynamic bring-up and complete teardown (`terraform destroy`).

## Resources Provisioned

| Resource | Purpose | Teardown Behavior |
|---|---|---|
| `google_storage_bucket.abr` | Uniform-access, public-access-prevented GCS bucket for project-state blobs, manifests, bindings & Gradle HTTP cache; auto-deletes objects after `bucket_ttl_days` (default `7`) | Deleted along with all cached objects when `force_destroy_bucket = true` |
| `google_artifact_registry_repository.abr` | Docker repository for `agent-build-reuse-server` images (keeps latest 3 versions) | Deleted on destroy |
| `google_service_account.server` | Least-privilege Cloud Run runtime SA with `roles/storage.objectAdmin` scoped strictly to the single bucket and `roles/secretmanager.secretAccessor` on stack secrets | Deleted on destroy |
| `google_secret_manager_secret.abr` (×3) | Stores Terraform-generated random `producer_token`, `ci_read_token`, and `signing_secret` | Deleted on destroy |
| `google_cloud_run_v2_service.abr_server` | Scale-to-zero (`min_instance_count = 0`, `512Mi`) Go HTTP server mounting secrets from Secret Manager | Deleted on destroy |
| `google_iam_workload_identity_pool*` _(optional)_ | GitHub Actions OIDC Workload Identity Federation bound strictly to `var.github_repository` when `enable_github_wif = true` | Deleted on destroy |

> **Note:** Enabled GCP APIs (`google_project_service.enabled`) set `disable_on_destroy = false` so tearing down an ephemeral test stack never disrupts other workloads in your GCP project.

## Input Variables

| Variable | Type | Default | Description |
|---|---|---|---|
| `project_id` | `string` | _(required)_ | Target GCP project ID |
| `github_repository` | `string` | _(required)_ | Target GitHub repo (`owner/repo`) scoped to tokens & optional WIF |
| `region` | `string` | `"us-central1"` | GCP region for bucket, Artifact Registry, and Cloud Run |
| `environment_name` | `string` | `"ephemeral"` | Stack suffix (`^[a-z][a-z0-9-]{0,19}$`) for isolated environments |
| `namespace` | `string` | `"default"` | Logical cache/checkpoint namespace |
| `server_image` | `string` | `""` | Artifact Registry image URI (set in step 2 after pushing image; handled automatically by `scripts/deploy-gcp.sh`) |
| `bucket_ttl_days` | `number` | `7` | Auto-expire cached objects older than N days |
| `force_destroy_bucket` | `bool` | `true` | Delete bucket + contents on `terraform destroy` |
| `allow_unauthenticated_invoker` | `bool` | `true` | Allow HTTPS traffic to reach Cloud Run (the Go server enforces scoped Bearer tokens on every route except `/healthz`) |
| `enable_github_wif` | `bool` | `false` | Also create GitHub OIDC WIF pool + invoker SA for private Cloud Run IAM mode (`allow_unauthenticated_invoker = false`) |
| `gcs_prefix` | `string` | `"abr-v1"` | Object prefix inside the GCS bucket |

## Outputs

| Output | Sensitive | Description |
|---|---|---|
| `gcs_bucket_name` | No | Ephemeral GCS bucket name |
| `artifact_registry_repo` | No | Artifact Registry Docker repo path |
| `cloud_run_url` | No | HTTPS base URL for `agent-build-reuse --remote` |
| `gradle_http_cache_url` | No | Scoped Gradle HTTP Build Cache URL (`<cloud_run_url>/cache/`) |
| `producer_token` | Yes | Write/bind Bearer token for the remote dev agent |
| `ci_read_token` | Yes | Read-only Bearer token for GitHub Actions CI |
| `signing_secret` | Yes | HMAC-SHA256 secret for manifest verification |
| `github_wif_provider` | No | WIF provider resource name (when `enable_github_wif = true`) |
| `github_invoker_service_account` | No | WIF invoker SA email (when `enable_github_wif = true`) |

## Usage

### Recommended: One-Command Deploy & Teardown

```bash
# Deploy (bootstraps Terraform, builds image remotely via Cloud Build, deploys Cloud Run)
./scripts/deploy-gcp.sh --project "<GCP_PROJECT>" --repo "<OWNER>/<REPO>" --env "test1" --region "us-central1"

# Tear down everything cleanly
./scripts/teardown-gcp.sh --project "<GCP_PROJECT>" --repo "<OWNER>/<REPO>" --env "test1" --region "us-central1"
```

### Manual Terraform Workflow

```bash
cd infra/terraform/gcp
cp terraform.tfvars.example terraform.tfvars
# Edit terraform.tfvars with your project_id and github_repository

terraform init
terraform apply                                     # Phase 1: bucket, Artifact Registry, SA, secrets
# Build & push cli/Dockerfile.server to $(terraform output -raw artifact_registry_repo)/agent-build-reuse-server:v1
terraform apply -var="server_image=<IMAGE_URI>"     # Phase 2: Cloud Run service

# Inspect sensitive outputs
terraform output -raw producer_token
terraform output -raw ci_read_token
terraform output -raw signing_secret

# Destroy everything
terraform destroy
```

### Security & Cost Notes

- **Two-layer trust boundary:** The remote dev agent holds `producer_token` (`PRODUCER_WRITE` + `PROMOTER_BIND`); GitHub Actions only receives `ci_read_token` (`CI_READ`, HTTP `403` on all `PUT` requests) plus `signing_secret` to verify HMAC-SHA256 `X-ABR-Signature` headers.
- **Scale-to-zero & TTL:** Cloud Run runs with `min_instance_count = 0`, and GCS auto-deletes objects after `bucket_ttl_days` (default 7 days).
- **State file note:** By default Terraform stores state locally in `infra/terraform/gcp/terraform.tfstate` (which contains generated secrets — never commit `*.tfstate` or `terraform.tfvars` to Git). For team use, configure a GCS Terraform backend block.
