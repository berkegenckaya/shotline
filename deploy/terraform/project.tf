data "google_project" "this" {}

locals {
  apis = [
    "artifactregistry.googleapis.com",
    "pubsub.googleapis.com",
    "run.googleapis.com",
    "secretmanager.googleapis.com",
    "sqladmin.googleapis.com",
  ]
  # Google's own Pub/Sub account, which moves messages to the dead-letter topic.
  pubsub_agent = "serviceAccount:service-${data.google_project.this.number}@gcp-sa-pubsub.iam.gserviceaccount.com"
}

resource "google_project_service" "apis" {
  for_each           = toset(local.apis)
  service            = each.value
  disable_on_destroy = false
}

resource "google_artifact_registry_repository" "images" {
  repository_id = "shotline"
  location      = var.region
  format        = "DOCKER"

  # Keep the last ten images so a rollback is one deploy away; drop the rest.
  cleanup_policies {
    id     = "keep-recent"
    action = "KEEP"
    most_recent_versions {
      keep_count = 10
    }
  }

  depends_on = [google_project_service.apis]
}

# One account per service, each with only what that service uses.
resource "google_service_account" "api" {
  account_id   = "shotline-api"
  display_name = "shotline ingest-api"
}

resource "google_service_account" "processor" {
  account_id   = "shotline-processor"
  display_name = "shotline processor and migrations"
}

resource "google_project_iam_member" "sql_client" {
  for_each = toset([google_service_account.api.member, google_service_account.processor.member])
  project  = var.project_id
  role     = "roles/cloudsql.client"
  member   = each.value
}
