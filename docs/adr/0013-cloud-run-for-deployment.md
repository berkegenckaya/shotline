# 13. Cloud Run for deployment

- Status: Accepted as the target; written as Terraform, not applied (see [ADR 0017](0017-host-the-public-demo-on-vercel-and-neon.md))
- Date: 2026-12-02, updated 2026-12-03

## Context

Both services are stateless containers. Traffic is low and bursty, and the deployment runs on a personal cloud account with a budget.

## Decision

Deploy both services to Cloud Run, with Cloud SQL for PostgreSQL, Pub/Sub, Secret Manager and Artifact Registry, provisioned with Terraform (`deploy/terraform`). The processor runs as one always-on instance with CPU allocated outside requests, since it polls the outbox and holds streaming pulls; migrations run as a Cloud Run job.

## Consequences

- The API scales to zero; no cluster to operate.
- Cloud Run sends SIGTERM with a short grace period, which the services already handle.
- Long-lived SSE connections count against Cloud Run's request timeout; `EventSource` reconnects and the catch-up covers it.
- Not free when idle: Cloud SQL and the always-on processor cost money every month, which is why the public demo runs elsewhere (ADR 0017).

## Alternatives considered

- **GKE.** More control, more to operate and pay for at this size.
- **Kubernetes manifests checked against a local cluster.** Planned at first, dropped: a second deployment description to keep in step, for a platform nothing here runs on.
