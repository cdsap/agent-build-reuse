#!/usr/bin/env bash
# Dynamically deploy an ephemeral GCP stack (GCS bucket + Artifact Registry + Secret Manager + Cloud Run server).
# Usage:
#   ./scripts/deploy-gcp.sh --project <gcp-project> --repo <owner/repo> [--env demo] [--region us-central1]
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"
TF_DIR="$REPO_ROOT/infra/terraform/gcp"

PROJECT_ID=""
GITHUB_REPO=""
ENV_NAME="ephemeral"
REGION="us-central1"
NAMESPACE="default"
TTL_DAYS="7"
ENABLE_OIDC="false"
OIDC_AUDIENCE="agent-build-reuse"

while [[ $# -gt 0 ]]; do
  case "$1" in
    --project)       PROJECT_ID="$2"; shift 2 ;;
    --repo)          GITHUB_REPO="$2"; shift 2 ;;
    --env)           ENV_NAME="$2"; shift 2 ;;
    --region)        REGION="$2"; shift 2 ;;
    --namespace)     NAMESPACE="$2"; shift 2 ;;
    --ttl-days)      TTL_DAYS="$2"; shift 2 ;;
    --oidc)          ENABLE_OIDC="true"; shift 1 ;;
    --oidc-audience) OIDC_AUDIENCE="$2"; shift 2 ;;
    *) echo "Unknown flag: $1" >&2; exit 1 ;;
  esac
done

if [[ -z "$PROJECT_ID" || -z "$GITHUB_REPO" ]]; then
  echo "Usage: $0 --project <gcp-project-id> --repo <owner/repo> [--env ephemeral] [--region us-central1]" >&2
  exit 1
fi

for bin in terraform gcloud; do
  command -v "$bin" >/dev/null 2>&1 || { echo "Missing required tool: $bin" >&2; exit 1; }
done

# Allow Terraform to authenticate with the active `gcloud auth login` session
# when Application Default Credentials (ADC) are not separately configured.
if [[ -z "${GOOGLE_OAUTH_ACCESS_TOKEN:-}" ]] && ! gcloud auth application-default print-access-token >/dev/null 2>&1; then
  export GOOGLE_OAUTH_ACCESS_TOKEN="$(gcloud auth print-access-token)"
fi

TF_VARS=(
  -var="project_id=$PROJECT_ID"
  -var="region=$REGION"
  -var="environment_name=$ENV_NAME"
  -var="github_repository=$GITHUB_REPO"
  -var="namespace=$NAMESPACE"
  -var="bucket_ttl_days=$TTL_DAYS"
  -var="enable_github_oidc_auth=$ENABLE_OIDC"
  -var="github_oidc_audience=$OIDC_AUDIENCE"
)

echo "==> [1/3] Bootstrapping GCP APIs, GCS bucket, Artifact Registry & secrets via Terraform..."
terraform -chdir="$TF_DIR" init -upgrade
terraform -chdir="$TF_DIR" apply -auto-approve "${TF_VARS[@]}"

AR_REPO="$(terraform -chdir="$TF_DIR" output -raw artifact_registry_repo)"
IMAGE_URI="${AR_REPO}/agent-build-reuse-server:$(date +%Y%m%d%H%M%S)"

echo "==> [2/3] Building & pushing Go Cloud Run server image via Cloud Build: $IMAGE_URI"
gcloud builds submit "$REPO_ROOT/cli" \
  --project "$PROJECT_ID" \
  --region "$REGION" \
  --config /dev/stdin <<EOF
steps:
  - name: 'gcr.io/cloud-builders/docker'
    args: ['build', '-f', 'Dockerfile.server', '-t', '${IMAGE_URI}', '.']
images:
  - '${IMAGE_URI}'
EOF

echo "==> [3/3] Deploying Cloud Run service backed by GCS..."
# Refresh OAuth token if we are using gcloud-derived token (Cloud Build can take >1m)
if [[ -n "${GOOGLE_OAUTH_ACCESS_TOKEN:-}" ]]; then
  export GOOGLE_OAUTH_ACCESS_TOKEN="$(gcloud auth print-access-token)"
fi
# Wait briefly for newly-created Service Account / Secret Manager IAM bindings to propagate
sleep 15
terraform -chdir="$TF_DIR" apply -auto-approve "${TF_VARS[@]}" -var="server_image=$IMAGE_URI"

CLOUD_RUN_URL="$(terraform -chdir="$TF_DIR" output -raw cloud_run_url)"
CACHE_URL="$(terraform -chdir="$TF_DIR" output -raw gradle_http_cache_url)"
BUCKET_NAME="$(terraform -chdir="$TF_DIR" output -raw gcs_bucket_name)"

cat <<EOF

====================================================================
Ephemeral Agent Build Reuse GCP Stack Ready!
====================================================================
  GCS Bucket:            gs://${BUCKET_NAME}
  Cloud Run Server URL:  ${CLOUD_RUN_URL}
  Gradle HTTP Cache URL: ${CACHE_URL}

Fetch sensitive tokens for your remote dev agent / GitHub Secrets:
  export ABR_SERVER_URL="${CLOUD_RUN_URL}"
  export ABR_PRODUCER_TOKEN="\$(terraform -chdir=infra/terraform/gcp output -raw producer_token)"
  export ABR_CI_READ_TOKEN="\$(terraform -chdir=infra/terraform/gcp output -raw ci_read_token)"
  export ABR_SIGNING_SECRET="\$(terraform -chdir=infra/terraform/gcp output -raw signing_secret)"

When finished testing, tear everything down cleanly (including bucket contents):
  ./scripts/teardown-gcp.sh --project ${PROJECT_ID} --repo ${GITHUB_REPO} --env ${ENV_NAME} --region ${REGION}
====================================================================
EOF
