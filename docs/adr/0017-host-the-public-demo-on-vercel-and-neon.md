# 17. Host the public demo on Vercel and Neon

- Status: Accepted
- Date: 2026-12-03

## Context

ADR 0013 chose Cloud Run, Cloud SQL and Pub/Sub, and the code is written
for them. A public demo has different needs from a production system: it
should cost nothing, stay up for months with almost no traffic, and need
no care. On GCP the floor is not zero even when idle: a Cloud SQL instance
runs all the time, and the processor needs an always-on instance because
it polls the outbox and holds streaming pulls open. That is a monthly bill
for a page that is mostly looked at in bursts.

The demo must still show the real system, not a mock: shots ingested over
HTTP, the outbox relayed through a real broker, the flight model, live
streaming over SSE and the coach on the real model.

## Decision

Run the public demo on free tiers, and keep GCP as the deployment the code
targets:

- **API** on Vercel's Go runtime. `cmd/server` is the path the runtime
  looks for; it calls the same `ingestapi.Run` as `cmd/ingest-api`.
- **Processor** as a Vercel daemon built from the same Dockerfile, so the
  relay and consumers run as one long-lived process, as on Cloud Run.
- **Broker:** Vercel Queues behind `BROKER=vercel`, through a small adapter
  (`internal/platform/vqueue`) that implements the same contracts as the
  Pub/Sub adapter: the relay's publisher and the consumers' handler, with
  retries and a dead-letter topic.
- **Postgres** on Neon. The services use its unpooled URL, because
  LISTEN/NOTIFY needs a direct connection.
- Everything in Frankfurt, next to the database.
- The GCP deployment is written as Terraform (`deploy/terraform`) and
  checked by `terraform validate` in CI, but not applied.

## Consequences

- The demo costs nothing. The free tiers are not unlimited: the daemon's
  free hours and the database's compute hours each last roughly half a
  month if the processor runs all the time, so it runs only while the demo
  is in use (`make demo-on`, `make demo-off`). With it off the pages and
  stored sessions still work; new shots wait in the outbox and are
  processed when it starts again, which is what the outbox is for.
- Vercel Queues has no ordering keys and no dead-letter policy. The
  consumers already tolerate out-of-order delivery, and the adapter
  dead-letters on its own after five attempts, so behaviour matches.
  It is also why messaging sits behind interfaces: swapping the broker
  touched one adapter and one switch, not the relay or the consumers.
- Two deployments to keep working instead of one. CI covers the GCP side
  only up to validation; it is applied by hand when needed.
- Tracing has no exporter on the demo; traces are seen locally in Jaeger.

## Alternatives considered

- **Deploy to GCP and pay for it.** The honest target, and Terraform makes
  it one `apply` away, but a fixed monthly cost for a demo was not worth it.
- **Fake the broker on the demo** (process in the API, no queue). Free and
  simpler, but the demo would no longer show the outbox and the consumers
  working across services, which is the point of the design.
