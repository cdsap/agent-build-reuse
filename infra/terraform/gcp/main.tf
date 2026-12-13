locals {
  name_prefix = "abr-${var.environment_name}-${random_id.stack.hex}"
  base_apis = toset([
    "storage.googleapis.com",
    "run.googleapis.com",
    "artifactregistry.googleapis.com",
    "secretmanager.googleapis.com",
    "cloudbuild.googleapis.com",
    "iam.googleapis.com",
  ])
  wif_apis    = var.enable_github_wif ? toset(["iamcredentials.googleapis.com", "sts.googleapis.com"]) : toset([])
  signer_apis = var.enable_direct_gcs_redirects ? toset(["iamcredentials.googleapis.com"]) : toset([])
}

resource "random_id" "stack" {
  byte_length = 3
}

resource "google_project_service" "enabled" {
  for_each           = setunion(local.base_apis, local.wif_apis, local.signer_apis)
  project            = var.project_id
  service            = each.value
  disable_on_destroy = false
}

# 1. Ephemeral GCS bucket for content-addressed project-state blobs, manifests, bindings & Gradle HTTP cache
resource "google_storage_bucket" "abr" {
  name                        = "${local.name_prefix}-cache"
  location                    = var.region
  project                     = var.project_id
  force_destroy               = var.force_destroy_bucket
  uniform_bucket_level_access = true
  public_access_prevention    = "enforced"

  lifecycle_rule {
    condition {
      age = var.bucket_ttl_days
    }
    action {
      type = "Delete"
    }
  }

  labels = {
    managed-by  = "terraform"
    component   = "agent-build-reuse"
    environment = var.environment_name
  }

  depends_on = [google_project_service.enabled]
}

# 2. Artifact Registry repository for the Go Cloud Run server container image
resource "google_artifact_registry_repository" "abr" {
  location      = var.region
  repository_id = local.name_prefix
  description   = "Ephemeral container repository for agent-build-reuse-server"
  format        = "DOCKER"

  cleanup_policies {
    id     = "keep-recent"
    action = "KEEP"
    most_recent_versions {
      keep_count = 3
    }
  }

  depends_on = [google_project_service.enabled]
}

# 3. Dedicated least-privilege Service Account for the Cloud Run runtime
resource "google_service_account" "server" {
  account_id   = substr("${local.name_prefix}-srv", 0, 30)
  display_name = "Agent Build Reuse Cloud Run Server (${var.environment_name})"
  depends_on   = [google_project_service.enabled]
}

resource "google_storage_bucket_iam_member" "server_bucket_admin" {
  bucket = google_storage_bucket.abr.name
  role   = "roles/storage.objectAdmin"
  member = "serviceAccount:${google_service_account.server.email}"
}

resource "google_service_account_iam_member" "server_self_signer" {
  count              = var.enable_direct_gcs_redirects ? 1 : 0
  service_account_id = google_service_account.server.name
  role               = "roles/iam.serviceAccountTokenCreator"
  member             = "serviceAccount:${google_service_account.server.email}"
}

# 4. Scoped bearer tokens & HMAC-SHA256 signing secret stored in Secret Manager
resource "random_password" "producer_token" {
  length  = 40
  special = false
}

resource "random_password" "ci_read_token" {
  length  = 40
  special = false
}

resource "random_password" "signing_secret" {
  length  = 48
  special = false
}

locals {
  secrets = {
    producer-token = random_password.producer_token.result
    ci-read-token  = random_password.ci_read_token.result
    signing-secret = random_password.signing_secret.result
  }
}

resource "google_secret_manager_secret" "abr" {
  for_each  = local.secrets
  secret_id = "${local.name_prefix}-${each.key}"

  replication {
    auto {}
  }

  depends_on = [google_project_service.enabled]
}

resource "google_secret_manager_secret_version" "abr" {
  for_each    = local.secrets
  secret      = google_secret_manager_secret.abr[each.key].id
  secret_data = each.value
}

resource "google_secret_manager_secret_iam_member" "server_access" {
  for_each  = local.secrets
  secret_id = google_secret_manager_secret.abr[each.key].secret_id
  role      = "roles/secretmanager.secretAccessor"
  member    = "serviceAccount:${google_service_account.server.email}"
}

# 5. Cloud Run v2 service (scales to zero when idle; deployed once var.server_image is provided)
resource "google_cloud_run_v2_service" "abr_server" {
  count               = var.server_image != "" ? 1 : 0
  name                = local.name_prefix
  location            = var.region
  ingress             = "INGRESS_TRAFFIC_ALL"
  deletion_protection = false

  template {
    service_account = google_service_account.server.email
    timeout         = "300s"

    scaling {
      min_instance_count = 0
      max_instance_count = 5
    }

    containers {
      image = var.server_image

      ports {
        container_port = 8080
      }

      resources {
        limits = {
          cpu    = "1"
          memory = "512Mi"
        }
      }

      env {
        name  = "ABR_GCS_BUCKET"
        value = google_storage_bucket.abr.name
      }
      env {
        name  = "ABR_GCS_PREFIX"
        value = var.gcs_prefix
      }
      env {
        name  = "ABR_REPOSITORY_ID"
        value = var.github_repository
      }
      env {
        name  = "ABR_NAMESPACE"
        value = var.namespace
      }
      env {
        name  = "ABR_OIDC_ENABLED"
        value = var.enable_github_oidc_auth ? "true" : "false"
      }
      env {
        name  = "ABR_OIDC_AUDIENCE"
        value = var.github_oidc_audience
      }
      env {
        name  = "ABR_DIRECT_GCS_THRESHOLD_BYTES"
        value = var.enable_direct_gcs_redirects ? tostring(var.direct_gcs_threshold_bytes) : "0"
      }
      env {
        name  = "ABR_SIGNER_SERVICE_ACCOUNT"
        value = var.enable_direct_gcs_redirects ? google_service_account.server.email : ""
      }
      env {
        name = "ABR_PRODUCER_TOKEN"
        value_source {
          secret_key_ref {
            secret  = google_secret_manager_secret.abr["producer-token"].secret_id
            version = "latest"
          }
        }
      }
      env {
        name = "ABR_CI_READ_TOKEN"
        value_source {
          secret_key_ref {
            secret  = google_secret_manager_secret.abr["ci-read-token"].secret_id
            version = "latest"
          }
        }
      }
      env {
        name = "ABR_SIGNING_SECRET"
        value_source {
          secret_key_ref {
            secret  = google_secret_manager_secret.abr["signing-secret"].secret_id
            version = "latest"
          }
        }
      }

      startup_probe {
        http_get {
          path = "/healthz"
        }
      }
    }
  }

  depends_on = [
    google_project_service.enabled,
    google_secret_manager_secret_version.abr,
    google_secret_manager_secret_iam_member.server_access,
    google_storage_bucket_iam_member.server_bucket_admin,
  ]
}

resource "google_cloud_run_v2_service_iam_member" "public_invoker" {
  count    = var.server_image != "" && var.allow_unauthenticated_invoker ? 1 : 0
  project  = var.project_id
  location = var.region
  name     = google_cloud_run_v2_service.abr_server[0].name
  role     = "roles/run.invoker"
  member   = "allUsers"
}

# 6. Optional GitHub Actions Workload Identity Federation (for private Cloud Run IAM invoker mode)
resource "google_iam_workload_identity_pool" "github" {
  count                     = var.enable_github_wif ? 1 : 0
  workload_identity_pool_id = "${local.name_prefix}-gha"
  display_name              = "GitHub Actions Pool (${var.environment_name})"
  depends_on                = [google_project_service.enabled]
}

resource "google_iam_workload_identity_pool_provider" "github" {
  count                              = var.enable_github_wif ? 1 : 0
  workload_identity_pool_id          = google_iam_workload_identity_pool.github[0].workload_identity_pool_id
  workload_identity_pool_provider_id = "github-oidc"
  display_name                       = "GitHub OIDC"

  oidc {
    issuer_uri = "https://token.actions.githubusercontent.com"
  }

  attribute_mapping = {
    "google.subject"       = "assertion.sub"
    "attribute.repository" = "assertion.repository"
    "attribute.ref"        = "assertion.ref"
  }

  attribute_condition = "assertion.repository == '${var.github_repository}'"
}

resource "google_service_account" "github_invoker" {
  count        = var.enable_github_wif ? 1 : 0
  account_id   = substr("${local.name_prefix}-gha", 0, 30)
  display_name = "GitHub Actions Cloud Run Invoker (${var.environment_name})"
  depends_on   = [google_project_service.enabled]
}

resource "google_service_account_iam_member" "github_wif_binding" {
  count              = var.enable_github_wif ? 1 : 0
  service_account_id = google_service_account.github_invoker[0].name
  role               = "roles/iam.workloadIdentityUser"
  member             = "principalSet://iam.googleapis.com/${google_iam_workload_identity_pool.github[0].name}/attribute.repository/${var.github_repository}"
}

resource "google_cloud_run_v2_service_iam_member" "github_invoker" {
  count    = var.server_image != "" && var.enable_github_wif ? 1 : 0
  project  = var.project_id
  location = var.region
  name     = google_cloud_run_v2_service.abr_server[0].name
  role     = "roles/run.invoker"
  member   = "serviceAccount:${google_service_account.github_invoker[0].email}"
}
