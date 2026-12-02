# shotline

A backend for golf launch monitors, written in Go. Devices send each shot
as it is hit; shotline stores it, computes the ball's flight with a physics
model, and streams the result to anyone watching the session live.

![A live session: balls landing on the range as they are hit, the last shot and carry per club](docs/img/live-session.gif)

*The live session page while a simulated launch monitor hits balls. Each
shot travels device → API → outbox → Pub/Sub → flight model → Postgres
NOTIFY → this page. Locally, a stored shot is processed in a median of
about 160 ms (p95 about 250 ms, 134 shots).*

## What it does

- **Ingest.** Devices authenticate with their own API key and post shots.
  Retries are safe: every write takes an `Idempotency-Key`.
- **Process.** Each shot becomes an event. A separate service runs it
  through a ball-flight model (drag and Magnus lift, integrated with RK4)
  and stores carry, total, peak height, offline distance and flight time.
- **Read.** Shots are listed with cursor pagination, and per-club stats
  show averages, percentiles and dispersion.
- **Watch live.** A short-lived, read-only link streams a session over
  Server-Sent Events to a page that shows each ball landing.
- **Coach.** When a session closes, a language model writes short coaching
  notes from the session's numbers. The output is held to a schema,
  validated again on our side, and stored with its prompt version, model
  and cost. Without an API key a rule-based fake coach is used.
- **Ask the coach.** On the watch page the golfer can ask about all their
  sessions ("did my driver get longer this week?"). A tool-calling agent
  loop in the API reads their data through five read-only tools and
  streams the answer, with step, cost and daily limits.

![The shot log on the watch page filling in live, ten shots per page](docs/img/shot-log.gif)

*Below the range, the shot log fills in as shots are processed. It pages
ten at a time and stays put while you read an older page.*

## Architecture

![Architecture: devices post shots to ingest-api, which writes the shot and an outbox row in one transaction; the processor relays outbox rows to Pub/Sub, computes flight metrics and NOTIFYs Postgres; the live hub LISTENs and streams to watch pages over SSE; messages that fail five times go to a dead-letter topic.](docs/img/architecture.svg)

Two services: `ingest-api` (HTTP, read side and live streams) and
`processor` (outbox relay and event consumers). They share PostgreSQL and
talk through Pub/Sub, which runs as the official emulator locally.

## Design decisions worth a look

| Problem | Approach | Where |
|---|---|---|
| Writing to the database *and* publishing an event can't be atomic | Transactional outbox: the event row commits with the shot; a relay publishes it afterwards, at least once, using `FOR UPDATE SKIP LOCKED` so relays can scale out | [`internal/outbox`](internal/outbox/relay.go) |
| At-least-once delivery means duplicates | Consumers record each event id in the same transaction as their work, and the API stores responses per `Idempotency-Key` | [`internal/processor`](internal/processor/shots.go), [`internal/ingest`](internal/ingest/service.go) |
| Shots of one session must be handled in order | Pub/Sub ordering keys per session; a failed event holds back later ones for the same session only | [`internal/platform/pubsub`](internal/platform/pubsub/pubsub.go) |
| Poison messages | Retries with backoff and a dead-letter topic after five attempts; failures no retry can fix (bad payload, a model refusal) go there at once. `shotctl replay-dlq` once the cause is fixed | [`replay.go`](internal/platform/pubsub/replay.go) |
| Deep pages and rows shifting during a live session | Keyset pagination on `(session_id, seq)` with opaque cursors | [`internal/stats`](internal/stats/service.go) |
| One slow browser must not stall the others | One `LISTEN` connection fans out to per-session subscribers; a subscriber that falls behind is dropped and catches up on reconnect | [`internal/live/hub.go`](internal/live/hub.go) |
| Browsers can't send auth headers on an event stream, and device keys can write | HMAC-signed watch tokens scoped to one session, valid for an hour | [`internal/auth/token.go`](internal/auth/token.go) |
| Reconnects after retries or replays could miss late metrics | Every (re)connect resends the session, then streams; the client upserts by id | [`internal/live/sse.go`](internal/live/sse.go) |
| Model output can be wrong, cut off or about clubs that were never hit | Strict structured output with a per-session schema, then our own validation for every coach; versioned prompt; model, tokens and cost stored per summary; the call runs outside any transaction | [`internal/coach`](internal/coach/coach.go), [`sessions.go`](internal/processor/sessions.go) |
| A model with tools could be talked into reading someone else's data | The athlete id is not a tool argument: it comes from a verified token and is bound in code, so the model can only name sessions, and other athletes' sessions are "not found" | [`internal/chat/tools.go`](internal/chat/tools.go) |
| An agent loop can run away on cost or never answer | At most six model calls per answer, the last one offered no tools so it must reply in text; a cost ceiling per answer, a context ceiling per conversation, daily limits per athlete, timeouts per call | [`internal/chat/agent.go`](internal/chat/agent.go) |
| A chat must be resumable and auditable | Append-only history in Postgres (a trigger rejects updates and deletes); turns written at the seq they were answered from, so racing turns conflict instead of interleaving | [`internal/chat/store.go`](internal/chat/store.go) |
| Watch and chat tokens carry the same claims | The purpose is signed into every token, so one kind never passes as the other even with a shared secret | [`internal/auth/token.go`](internal/auth/token.go) |
| Deploys must not hang on open streams | Streams end on shutdown; the server drains in-flight requests on SIGTERM | [`cmd/ingest-api`](cmd/ingest-api/main.go) |

The stack is deliberately plain: the standard library's `net/http`,
`pgx` with `sqlc`-generated queries, `goose` migrations and `slog`. The
watch page is a single HTML file embedded in the binary, with no frontend
build.

## Run it locally

You need Go 1.27+ and Docker.

```sh
make up              # PostgreSQL + Pub/Sub emulator, then migrations
make run-api         # terminal 1: ingest-api on :8080
make run-processor   # terminal 2: relay + consumer on :8081
make demo            # terminal 3: fake launch monitor; prints a watch link
```

Coaching notes appear when the demo closes its session, and the printed
link includes a chat token, so the page also shows "Ask the coach". Both
use offline fakes unless the processor and the API have `OPENAI_API_KEY`
set; the model defaults to `gpt-6-luna` (see `.env.example`). `make eval`
checks the chat against the real model (opt-in, costs a few cents).

Open the printed link to watch the session. To change what gets hit:

```sh
make demo DEMO_ARGS="-shots 60 -interval 1s -clubs pw,9i,7i,5i,3w,dr"
```

## API

| Method and path | Auth | |
|---|---|---|
| `POST /v1/sessions` | device key | Start a session |
| `POST /v1/sessions/{id}/shots` | device key + `Idempotency-Key` | Record a shot |
| `POST /v1/sessions/{id}/close` | device key | Close a session |
| `GET /v1/sessions/{id}/shots?cursor=&limit=` | device key | Shots with metrics, paginated |
| `GET /v1/athletes/{id}/stats?club=` | device key | Per-club stats |
| `GET /v1/sessions/{id}/summary` | device key | Coaching summary once the session is closed |
| `POST /v1/sessions/{id}/watch-token` | device key | Issue a watch link |
| `GET /v1/sessions/{id}/live?token=` | watch token | Server-Sent Events stream |
| `GET /watch/{id}?token=` | watch token | Live session page (`#chat=` adds the chat) |
| `POST /v1/chat/token` | device key | Issue a chat token for the device's athlete |
| `POST /v1/chat/conversations` | chat token | Start a conversation |
| `GET /v1/chat/conversations/{id}` | chat token | What was said so far |
| `POST /v1/chat/conversations/{id}/messages` | chat token | Ask; the answer streams as Server-Sent Events |
| `GET /healthz`, `GET /readyz` | none | Liveness and readiness |

Errors use RFC 9457 `application/problem+json`. Device keys are created
with `go run ./cmd/shotctl create-device -athlete "Name"`; only their
SHA-256 hash is stored.

## Tests

```sh
make test         # everything, including Docker-backed integration tests, with -race
make test-short   # unit tests only, no Docker
```

Integration tests run against a real PostgreSQL in a container and against
the Pub/Sub emulator. They cover failure paths as well as happy paths: a
killed database connection, a slow subscriber, retried requests, poison
messages.

## Layout

```
cmd/
  ingest-api/    HTTP API, read side and live streams
  processor/     outbox relay and event consumers
  shotctl/       operator CLI: migrate, create-device, replay-dlq
  simulator/     fake launch monitor for demos
internal/
  ingest/        sessions and shots, validation, idempotency
  outbox/        relay from the outbox table to Pub/Sub
  processor/     shot-metrics consumer
  physics/       ball-flight model
  stats/         read queries and pagination
  live/          LISTEN/NOTIFY hub, SSE, watch page
  coach/         session coaching summaries
  chat/          coach chat: agent loop, tools, history, HTTP
  auth/          device keys and signed tokens
  events/        message contracts between services
  platform/      config, HTTP plumbing, Postgres, Pub/Sub, logging
db/              migrations and sqlc queries
```

## Status

Done: ingest, event pipeline with dead-lettering, flight model, read API,
live streaming and the watch page, AI coaching summaries, coach chat.

Next: OpenTelemetry tracing across both services, CI with linting and
load tests, then Terraform and a deployment to Cloud Run with Cloud SQL. The phases are in
[docs/plan.md](docs/plan.md), and every significant decision has an
[ADR](docs/adr/README.md).

## How it was built

I was new to Go when I started this. I built it with an AI coding assistant
as a pair, and I documented how: who made which decisions, how the AI's
output was checked, and every mistake it made along the way. See
[docs/ai-workflow.md](docs/ai-workflow.md) and the raw
[docs/ai-log.md](docs/ai-log.md).
