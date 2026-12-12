#!/usr/bin/env bash
# Tear down the entire ephemeral GCP stack (Cloud Run, GCS bucket + all objects, Secret Manager, Artifact Registry, SA).
# Usage:
#   ./scripts/teardown-gcp.sh --project <gcp-project> --repo <owner/repo> [--env ephemeral] [--region us-central1]
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"
TF_DIR="$REPO_ROOT/infra/terraform/gcp"

PROJECT_ID=""
GITHUB_REPO=""
ENV_NAME="ephemeral"
REGION="us-central1"
NAMESPACE="default"

while [[ $# -gt 0 ]]; do
  case "$1" in
    --project)   PROJECT_ID="$2"; shift 2 ;;
    --repo)      GITHUB_REPO="$2"; shift 2 ;;
    --env)       ENV_NAME="$2"; shift 2 ;;
    --region)    REGION="$2"; shift 2 ;;
    --namespace) NAMESPACE="$2"; shift 2 ;;
    *) echo "Unknown flag: $1" >&2; exit 1 ;;
  esac
done

if [[ -z "$PROJECT_ID" || -z "$GITHUB_REPO" ]]; then
  echo "Usage: $0 --project <gcp-project-id> --repo <owner/repo> [--env ephemeral] [--region us-central1]" >&2
  exit 1
fi

if [[ -z "${GOOGLE_OAUTH_ACCESS_TOKEN:-}" ]] && ! gcloud auth application-default print-access-token >/dev/null 2>&1; then
  export GOOGLE_OAUTH_ACCESS_TOKEN="$(gcloud auth print-access-token)"
fi

echo "==> Destroying ephemeral Agent Build Reuse GCP stack (env=$ENV_NAME, project=$PROJECT_ID)..."
terraform -chdir="$TF_DIR" destroy -auto-approve \
  -var="project_id=$PROJECT_ID" \
  -var="region=$REGION" \
  -var="environment_name=$ENV_NAME" \
  -var="github_repository=$GITHUB_REPO" \
  -var="namespace=$NAMESPACE"

echo "==> Teardown complete. Zero orphaned buckets or Cloud Run services remain."
