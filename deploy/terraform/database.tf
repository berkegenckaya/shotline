resource "google_sql_database_instance" "main" {
  name                = "shotline"
  database_version    = "POSTGRES_17"
  region              = var.region
  deletion_protection = var.deletion_protection

  settings {
    edition           = "ENTERPRISE" # the shared-core tiers exist only here
    tier              = var.db_tier
    availability_type = "ZONAL"
    disk_autoresize   = true

    backup_configuration {
      enabled                        = true
      point_in_time_recovery_enabled = true
    }

    # A public IP with no authorised networks: nothing can connect to it
    # directly. Cloud Run reaches it through the Cloud SQL connector socket,
    # which IAM authorises (roles/cloudsql.client) and which encrypts.
    # A private IP would need a VPC and a connector, more than a demo needs.
    ip_configuration {
      ipv4_enabled = true
      ssl_mode     = "ENCRYPTED_ONLY"
    }
  }

  depends_on = [google_project_service.apis]
}

resource "google_sql_database" "shotline" {
  name     = "shotline"
  instance = google_sql_database_instance.main.name
}

# Letters and digits only, so the password needs no escaping in a URL.
resource "random_password" "db" {
  length  = 32
  special = false
}

resource "google_sql_user" "shotline" {
  name     = "shotline"
  instance = google_sql_database_instance.main.name
  password = random_password.db.result
}

locals {
  # pgx connects to the unix socket Cloud Run mounts at /cloudsql/<instance>.
  # A direct connection, not a pooler, which LISTEN/NOTIFY needs.
  database_url = "postgres://${google_sql_user.shotline.name}:${random_password.db.result}@/${google_sql_database.shotline.name}?host=/cloudsql/${google_sql_database_instance.main.connection_name}"
}
