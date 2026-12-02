# Plan

## Goal

An event-driven Go backend for golf launch-monitor data that is small
enough to explain line by line, and built the way a production system
would be. The aim is maturity over flash: few moving parts, but each one
done properly, with tests for its failure paths.

## What the system does

1. A device opens a session and posts each shot; retries never create a
   duplicate or lose a shot.
2. Each shot is processed asynchronously: a physics model computes carry,
   total, peak height, offline distance and flight time.
3. Athletes get their numbers back: shots per session, and per-club
   averages, spread and personal bests.
4. A session can be watched live.
5. When a session closes, an AI coaching summary is produced.
6. Athletes can ask a coach questions about their own data (planned).

## Principles

- **Standard library first.** `net/http`, `log/slog`, `context`. A
  dependency needs a stated reason.
- **SQL stays SQL.** `pgx` and `sqlc`-generated, type-checked queries; no
  ORM.
- **Assume delivery is at least once.** Every consumer and every write
  endpoint is idempotent.
- **Test the failure paths** against real infrastructure (Postgres in a
  container, the Pub/Sub emulator), with the race detector on.
- **Small commits** that each build on their own, with messages that say
  why.
- **Record decisions** as ADRs in [adr/](adr/), and AI mistakes in
  [ai-log.md](ai-log.md) as they happen.

## Phases

| # | Phase | Delivers | Status |
|---|---|---|---|
| 1 | Skeleton | Config, structured logging, health checks, HTTP plumbing, Postgres and Pub/Sub emulator in Compose, migrations, sqlc | Done |
| 2 | Ingest API | Device API keys, sessions and shots, validation, RFC 9457 errors, idempotency keys, outbox writes | Done |
| 3 | Event pipeline | Outbox relay, Pub/Sub with ordering and dead-lettering, idempotent processor, ball-flight model, `replay-dlq` | Done |
| 4 | Read side and live view | Shots with cursor pagination, per-club stats, LISTEN/NOTIFY hub, watch tokens, SSE, watch page, fake launch monitor | Done |
| 5 | AI coaching summary | Summary when a session closes: asynchronous, strict structured output plus our own validation, versioned prompt, cost per call, shown live on the watch page, deterministic fake for tests ([ADR 0014](adr/0014-ai-coaching-summary-runs-asynchronously.md)) | Done |
| 6 | Coach chat (agent) | Chat on the watch page; a tool-calling loop hosted in the service with read-only, athlete-scoped tools, step and cost limits, append-only history, streamed answers, scripted fake model for tests and an opt-in eval set ([ADR 0015](adr/0015-coach-chat-agent-loop-hosted-in-the-service.md)) | Done |
| 7 | Observability and quality | OpenTelemetry traces carried across Pub/Sub, metrics, permanent errors sent straight to the dead-letter topic, CI (lint, race tests, build, AI review on pull requests), k6 load test with numbers in the README | Done |
| 8 | Deployment | One image for every binary; a free hosted demo on Vercel and Neon with a Vercel Queues adapter ([ADR 0017](adr/0017-host-the-public-demo-on-vercel-and-neon.md)); Terraform for Cloud Run, Cloud SQL, Pub/Sub and Secret Manager, validated in CI but not applied | Done |
| 9 | Documentation | README with the architecture diagram, ADRs, AI workflow; an OpenAPI description served by the API and checked against its routes ([ADR 0018](adr/0018-hand-written-openapi-checked-against-the-routes.md)) | Done |

The minimum to show is phases 1 to 4 plus a basic deployment. Everything
after that is added on top without changing the core.

## Deliberately not done (yet)

These are known next steps at higher scale, left out on purpose because
the current load does not need them:

- Partitioning `shots` by time.
- Read replicas for the stats queries.
- Exporting events to a warehouse for analytics.
- Publishing a whole outbox batch before waiting on results. The relay
  tops out near 100 messages a second, 30 to 40 times what a full range
  sends ([load test](load-test.md)).
- A separate worker pool in the processor. Pub/Sub flow control
  (`MaxOutstandingMessages`) bounds concurrency instead.

## How a phase is verified

- `make test` is green: unit and integration tests, with `-race`.
- `golangci-lint` reports no issues.
- Every commit on the branch builds and vets on its own.
- The feature is exercised end to end against running services; for the
  watch page, with a headless browser and screenshots.
- Failure injection where it applies: retried requests, a killed
  processor or database connection, poison messages.
