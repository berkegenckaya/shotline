# 13. Cloud Run for deployment

- Status: Proposed
- Date: 2026-12-02

## Context

Both services are stateless containers. Traffic is low and bursty, and the deployment runs on a personal cloud account with a budget.

## Decision

Deploy both services to Cloud Run, with Cloud SQL for PostgreSQL, Pub/Sub, Secret Manager and Artifact Registry, provisioned with Terraform. Keep Kubernetes manifests in the repository and check them in CI with a local cluster.

## Consequences

- Scales to zero; no cluster to operate or pay for.
- Cloud Run sends SIGTERM with a short grace period, which the services already handle.
- Long-lived SSE connections count against Cloud Run's request timeout; `EventSource` reconnects and the catch-up covers it.
- The Kubernetes manifests show the same services would run on a cluster.

## Alternatives considered

- **GKE.** More control, more to operate and pay for at this size.
