output "api_url" {
  description = "Public URL of the ingest API; the simulator's -api flag."
  value       = google_cloud_run_v2_service.api.uri
}

output "image_repository" {
  description = "Where to push the image: <this>/shotline:<tag>."
  value       = "${var.region}-docker.pkg.dev/${var.project_id}/${google_artifact_registry_repository.images.repository_id}"
}

output "sql_instance" {
  description = "Cloud SQL connection name, for the Cloud SQL Auth Proxy."
  value       = google_sql_database_instance.main.connection_name
}
