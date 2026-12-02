variable "project_id" {
  description = "GCP project to deploy into."
  type        = string
}

variable "region" {
  description = "Region for Cloud Run, Cloud SQL and Artifact Registry."
  type        = string
  default     = "europe-west1"
}

variable "image" {
  description = "Container image with all binaries (see Dockerfile), e.g. europe-west1-docker.pkg.dev/<project>/shotline/shotline:<git sha>."
  type        = string
}

variable "db_tier" {
  description = "Cloud SQL machine tier. The smallest shared-core tier is enough for a demo."
  type        = string
  default     = "db-f1-micro"
}

variable "deletion_protection" {
  description = "Protect the database from terraform destroy. Turn off only for a throwaway project."
  type        = bool
  default     = true
}

variable "coach_model" {
  description = "Model for coaching notes and the coach chat."
  type        = string
  default     = "gpt-6-luna"
}

variable "chat_daily_questions" {
  description = "Coach chat questions per athlete per UTC day (0 = no limit)."
  type        = number
  default     = 50
}

variable "chat_daily_cost_usd" {
  description = "Coach chat spend per athlete per UTC day in USD (0 = no limit)."
  type        = number
  default     = 1
}

variable "coach_price_in" {
  description = "Model price in USD per million input tokens, for cost logs and limits."
  type        = number
  default     = 0.10
}

variable "coach_price_out" {
  description = "Model price in USD per million output tokens."
  type        = number
  default     = 0.50
}

variable "use_model" {
  description = <<-EOT
    Run both coach features on the real model. The key is kept out of
    Terraform state: add it once with
      gcloud secrets versions add shotline-openai-api-key --data-file=-
    before applying with this set. When false the services use offline fakes.
  EOT
  type        = bool
  default     = false
}
