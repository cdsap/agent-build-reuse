variable "project_id" {
  description = "GCP project ID where the ephemeral Agent Build Reuse stack will be deployed."
  type        = string
}

variable "region" {
  description = "GCP region for Cloud Run, Artifact Registry, and GCS bucket."
  type        = string
  default     = "us-central1"
}

variable "environment_name" {
  description = "Short stack identifier (lowercase letters/numbers/hyphens, e.g. dev, test1) for isolated ephemeral deployments."
  type        = string
  default     = "ephemeral"

  validation {
    condition     = can(regex("^[a-z][a-z0-9-]{0,19}$", var.environment_name))
    error_message = "environment_name must start with a lowercase letter and contain only lowercase letters, digits, and hyphens (max 20 chars)."
  }
}

variable "github_repository" {
  description = "Target GitHub repository in owner/repo format (e.g. cdsap/my-app) scoped to the issued tokens."
  type        = string
}

variable "namespace" {
  description = "Logical checkpoint/cache namespace within the repository."
  type        = string
  default     = "default"
}

variable "server_image" {
  description = "Full Artifact Registry container image URI for agent-build-reuse-server. Leave empty during phase-1 bootstrap before pushing the image."
  type        = string
  default     = ""
}

variable "bucket_ttl_days" {
  description = "Lifecycle rule: automatically expire cached blobs and manifests older than this many days."
  type        = number
  default     = 7
}

variable "force_destroy_bucket" {
  description = "Allow `terraform destroy` to delete the GCS bucket even when it contains cached objects (recommended for ephemeral test stacks)."
  type        = bool
  default     = true
}

variable "allow_unauthenticated_invoker" {
  description = "Allow HTTPS traffic to reach Cloud Run (the Go server enforces scoped Bearer tokens on every API route except /healthz). Set false and enable_github_wif=true to add an extra GCP IAM invoker layer."
  type        = bool
  default     = true
}

variable "enable_github_wif" {
  description = "Provision a GitHub Actions Workload Identity Federation pool + OIDC provider bound strictly to var.github_repository."
  type        = bool
  default     = false
}

variable "gcs_prefix" {
  description = "Object key prefix inside the GCS bucket."
  type        = string
  default     = "abr-v1"
}

variable "enable_github_oidc_auth" {
  description = "Enable keyless GitHub Actions RS256 OIDC JWT verification on the Go Cloud Run server (grants CI_READ strictly for var.github_repository)."
  type        = bool
  default     = false
}

variable "github_oidc_audience" {
  description = "Expected aud claim for GitHub Actions OIDC JWTs when enable_github_oidc_auth is true."
  type        = string
  default     = "agent-build-reuse"
}

variable "enable_direct_gcs_redirects" {
  description = "Enable GCS V4 Signed URLs for large blob GETs (HTTP 307 redirect) and PUTs (POST .../upload-url) to bypass Cloud Run's 32 MiB HTTP/1.1 limit and offload bulk transfer directly to GCS."
  type        = bool
  default     = true
}

variable "direct_gcs_threshold_bytes" {
  description = "Minimum blob size in bytes to redirect directly to GCS when enable_direct_gcs_redirects is true."
  type        = number
  default     = 4194304
}
