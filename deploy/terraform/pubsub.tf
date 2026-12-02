# The same topology the processor creates on the emulator
# (internal/platform/pubsub.EnsureTopology). In GCP Terraform owns it and the
# processor's account cannot create topics.

locals {
  dead_letter_topic = "shotline.dead-letter"
  topics            = toset(["shots.recorded", "sessions.closed", local.dead_letter_topic])
  # consumer subscription => topic
  subscriptions = {
    "processor.shots"    = "shots.recorded"
    "processor.sessions" = "sessions.closed"
  }
}

resource "google_pubsub_topic" "topics" {
  for_each   = local.topics
  name       = each.value
  depends_on = [google_project_service.apis]
}

resource "google_pubsub_subscription" "consumers" {
  for_each = local.subscriptions
  name     = each.key
  topic    = google_pubsub_topic.topics[each.value].id

  ack_deadline_seconds    = 30
  enable_message_ordering = true # one session's shots in order

  retry_policy {
    minimum_backoff = "1s"
    maximum_backoff = "60s"
  }

  dead_letter_policy {
    dead_letter_topic     = google_pubsub_topic.topics[local.dead_letter_topic].id
    max_delivery_attempts = 5
  }
}

# Holds dead letters until `shotctl replay-dlq` republishes them.
resource "google_pubsub_subscription" "dead_letter_inspect" {
  name                       = "${local.dead_letter_topic}.inspect"
  topic                      = google_pubsub_topic.topics[local.dead_letter_topic].id
  ack_deadline_seconds       = 30
  message_retention_duration = "604800s" # 7 days, the maximum
}

# The processor publishes to every topic (the relay, and dead letters for
# failures no retry can fix) and pulls from its subscriptions.
resource "google_pubsub_topic_iam_member" "processor_publishes" {
  for_each = local.topics
  topic    = google_pubsub_topic.topics[each.value].id
  role     = "roles/pubsub.publisher"
  member   = google_service_account.processor.member
}

resource "google_pubsub_subscription_iam_member" "processor_pulls" {
  for_each     = merge(google_pubsub_subscription.consumers, { inspect = google_pubsub_subscription.dead_letter_inspect })
  subscription = each.value.id
  role         = "roles/pubsub.subscriber"
  member       = google_service_account.processor.member
}

# Pub/Sub moves a message to the dead-letter topic itself after five
# attempts; it needs to publish there and to ack the original.
resource "google_pubsub_topic_iam_member" "agent_publishes_dead_letters" {
  topic  = google_pubsub_topic.topics[local.dead_letter_topic].id
  role   = "roles/pubsub.publisher"
  member = local.pubsub_agent
}

resource "google_pubsub_subscription_iam_member" "agent_acks_dead_letters" {
  for_each     = google_pubsub_subscription.consumers
  subscription = each.value.id
  role         = "roles/pubsub.subscriber"
  member       = local.pubsub_agent
}
