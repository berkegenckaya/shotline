# Secrets reach the services as environment variables from Secret Manager,
# never as plain values in the service definition.

resource "random_password" "live_token" {
  length  = 48
  special = false
}

locals {
  # Secrets whose value Terraform generates (and so holds in its state).
  generated = {
    "shotline-database-url"      = local.database_url
    "shotline-live-token-secret" = random_password.live_token.result
  }
  # Which service reads which secret.
  secret_readers = {
    "api/database-url"       = { sa = google_service_account.api.member, secret = "shotline-database-url" }
    "api/live-token"         = { sa = google_service_account.api.member, secret = "shotline-live-token-secret" }
    "api/openai"             = { sa = google_service_account.api.member, secret = "shotline-openai-api-key" }
    "processor/database-url" = { sa = google_service_account.processor.member, secret = "shotline-database-url" }
    "processor/openai"       = { sa = google_service_account.processor.member, secret = "shotline-openai-api-key" }
  }
}

resource "google_secret_manager_secret" "secrets" {
  for_each  = toset(["shotline-database-url", "shotline-live-token-secret", "shotline-openai-api-key"])
  secret_id = each.value

  replication {
    auto {}
  }

  depends_on = [google_project_service.apis]
}

resource "google_secret_manager_secret_version" "generated" {
  for_each    = toset(keys(local.generated))
  secret      = google_secret_manager_secret.secrets[each.value].id
  secret_data = local.generated[each.value]
}

# The model key has no version here on purpose: it is added by hand (see
# var.use_model), so it never passes through Terraform.

resource "google_secret_manager_secret_iam_member" "readers" {
  for_each  = local.secret_readers
  secret_id = google_secret_manager_secret.secrets[each.value.secret].id
  role      = "roles/secretmanager.secretAccessor"
  member    = each.value.sa
}
