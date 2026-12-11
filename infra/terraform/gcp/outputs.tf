output "gcs_bucket_name" {
  description = "Ephemeral GCS bucket backing checkpoints, blobs, and Gradle HTTP build cache."
  value       = google_storage_bucket.abr.name
}

output "artifact_registry_repo" {
  description = "Artifact Registry Docker repository base path for agent-build-reuse-server images."
  value       = "${var.region}-docker.pkg.dev/${var.project_id}/${google_artifact_registry_repository.abr.repository_id}"
}

output "cloud_run_url" {
  description = "HTTPS base URL for agent-build-reuse-server (pass to --remote)."
  value       = length(google_cloud_run_v2_service.abr_server) > 0 ? google_cloud_run_v2_service.abr_server[0].uri : ""
}

output "gradle_http_cache_url" {
  description = "Scoped Gradle HTTP Build Cache URL (pass to --target-cache / HttpBuildCache)."
  value       = length(google_cloud_run_v2_service.abr_server) > 0 ? "${google_cloud_run_v2_service.abr_server[0].uri}/cache/" : ""
}

output "producer_token" {
  description = "Write/bind bearer token for the remote development agent."
  value       = random_password.producer_token.result
  sensitive   = true
}

output "ci_read_token" {
  description = "Read-only bearer token for GitHub Actions CI."
  value       = random_password.ci_read_token.result
  sensitive   = true
}

output "signing_secret" {
  description = "HMAC-SHA256 secret for manifest provenance signing and verification."
  value       = random_password.signing_secret.result
  sensitive   = true
}

output "github_wif_provider" {
  description = "Workload Identity Provider resource name (when enable_github_wif = true)."
  value       = var.enable_github_wif ? google_iam_workload_identity_pool_provider.github[0].name : ""
}

output "github_invoker_service_account" {
  description = "Service account email for GitHub Actions WIF (when enable_github_wif = true)."
  value       = var.enable_github_wif ? google_service_account.github_invoker[0].email : ""
}
