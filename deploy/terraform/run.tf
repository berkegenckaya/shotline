# Both services and the migration job run the same image (see Dockerfile);
# the command picks the binary.

locals {
  sql_instance = google_sql_database_instance.main.connection_name

  coach_env = {
    COACH_MODEL     = var.coach_model
    COACH_PRICE_IN  = tostring(var.coach_price_in)
    COACH_PRICE_OUT = tostring(var.coach_price_out)
  }
}

resource "google_cloud_run_v2_service" "api" {
  name                = "ingest-api"
  location            = var.region
  ingress             = "INGRESS_TRAFFIC_ALL"
  deletion_protection = false

  template {
    service_account = google_service_account.api.email
    # Live streams stay open; the page reconnects when one is cut and the
    # catch-up on reconnect resends the session (ADR 0009).
    timeout = "3600s"

    scaling {
      min_instance_count = 0 # scale to zero when nobody is hitting balls
      max_instance_count = 4 # keeps connections under the small tier's limit
    }

    volumes {
      name = "cloudsql"
      cloud_sql_instance {
        instances = [local.sql_instance]
      }
    }

    containers {
      image   = var.image
      command = ["/usr/local/bin/ingest-api"]

      ports {
        container_port = 8080
      }

      env {
        name  = "GCP_PROJECT_ID"
        value = var.project_id
      }
      env {
        name  = "CHAT_DAILY_QUESTIONS"
        value = tostring(var.chat_daily_questions)
      }
      env {
        name  = "CHAT_DAILY_COST_USD"
        value = tostring(var.chat_daily_cost_usd)
      }
      dynamic "env" {
        for_each = local.coach_env
        content {
          name  = env.key
          value = env.value
        }
      }
      env {
        name = "DATABASE_URL"
        value_source {
          secret_key_ref {
            secret  = google_secret_manager_secret.secrets["shotline-database-url"].secret_id
            version = "latest"
          }
        }
      }
      env {
        name = "LIVE_TOKEN_SECRET"
        value_source {
          secret_key_ref {
            secret  = google_secret_manager_secret.secrets["shotline-live-token-secret"].secret_id
            version = "latest"
          }
        }
      }
      dynamic "env" {
        for_each = var.use_model ? [1] : []
        content {
          name = "OPENAI_API_KEY"
          value_source {
            secret_key_ref {
              secret  = google_secret_manager_secret.secrets["shotline-openai-api-key"].secret_id
              version = "latest"
            }
          }
        }
      }

      volume_mounts {
        name       = "cloudsql"
        mount_path = "/cloudsql"
      }

      startup_probe {
        http_get {
          path = "/readyz"
        }
      }
      liveness_probe {
        http_get {
          path = "/healthz"
        }
      }
    }
  }

  depends_on = [
    google_secret_manager_secret_iam_member.readers,
    google_secret_manager_secret_version.generated,
    google_project_iam_member.sql_client,
  ]
}

# Devices and browsers call the API directly; auth is the API's own
# (device keys and signed tokens), not IAM.
resource "google_cloud_run_v2_service_iam_member" "api_public" {
  name     = google_cloud_run_v2_service.api.name
  location = var.region
  role     = "roles/run.invoker"
  member   = "allUsers"
}

# The processor polls the outbox and holds streaming pulls open, so it has
# to run all the time with its CPU on, not only during requests. Its HTTP
# port serves only health checks and is not reachable from outside.
resource "google_cloud_run_v2_service" "processor" {
  name                = "processor"
  location            = var.region
  ingress             = "INGRESS_TRAFFIC_INTERNAL_ONLY"
  deletion_protection = false

  template {
    service_account = google_service_account.processor.email

    scaling {
      # The relay scales out safely (FOR UPDATE SKIP LOCKED), but one
      # instance covers the measured load many times over (docs/load-test.md).
      min_instance_count = 1
      max_instance_count = 1
    }

    volumes {
      name = "cloudsql"
      cloud_sql_instance {
        instances = [local.sql_instance]
      }
    }

    containers {
      image   = var.image
      command = ["/usr/local/bin/processor"]

      resources {
        cpu_idle = false # CPU stays allocated between requests
        limits = {
          cpu    = "1"
          memory = "512Mi"
        }
      }

      env {
        name  = "GCP_PROJECT_ID"
        value = var.project_id
      }
      env {
        name  = "BROKER"
        value = "pubsub"
      }
      dynamic "env" {
        for_each = local.coach_env
        content {
          name  = env.key
          value = env.value
        }
      }
      env {
        name = "DATABASE_URL"
        value_source {
          secret_key_ref {
            secret  = google_secret_manager_secret.secrets["shotline-database-url"].secret_id
            version = "latest"
          }
        }
      }
      dynamic "env" {
        for_each = var.use_model ? [1] : []
        content {
          name = "OPENAI_API_KEY"
          value_source {
            secret_key_ref {
              secret  = google_secret_manager_secret.secrets["shotline-openai-api-key"].secret_id
              version = "latest"
            }
          }
        }
      }

      volume_mounts {
        name       = "cloudsql"
        mount_path = "/cloudsql"
      }

      startup_probe {
        http_get {
          path = "/readyz"
        }
      }
      liveness_probe {
        http_get {
          path = "/healthz"
        }
      }
    }
  }

  depends_on = [
    google_secret_manager_secret_iam_member.readers,
    google_secret_manager_secret_version.generated,
    google_project_iam_member.sql_client,
    google_pubsub_subscription_iam_member.processor_pulls,
    google_pubsub_topic_iam_member.processor_publishes,
  ]
}

# Migrations run as a job before a deploy that needs them:
#   gcloud run jobs execute shotline-migrate --region <region> --wait
resource "google_cloud_run_v2_job" "migrate" {
  name                = "shotline-migrate"
  location            = var.region
  deletion_protection = false

  template {
    template {
      service_account = google_service_account.processor.email
      max_retries     = 1

      volumes {
        name = "cloudsql"
        cloud_sql_instance {
          instances = [local.sql_instance]
        }
      }

      containers {
        image   = var.image
        command = ["/usr/local/bin/shotctl", "migrate"]

        env {
          name = "DATABASE_URL"
          value_source {
            secret_key_ref {
              secret  = google_secret_manager_secret.secrets["shotline-database-url"].secret_id
              version = "latest"
            }
          }
        }

        volume_mounts {
          name       = "cloudsql"
          mount_path = "/cloudsql"
        }
      }
    }
  }

  depends_on = [
    google_secret_manager_secret_iam_member.readers,
    google_secret_manager_secret_version.generated,
    google_project_iam_member.sql_client,
  ]
}
