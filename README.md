# shotline

A backend for golf launch monitors, written in Go. Devices send each shot
as it is hit; shotline stores it, computes the ball's flight with a physics
model, and streams the result to anyone watching the session live. An AI
coach writes notes when a session ends and answers the golfer's questions
through a tool-calling agent that reads only their own data.

**Live demo: [shotline-alpha.vercel.app/demo](https://shotline-alpha.vercel.app/demo)**
opens a 30-shot session with its coaching notes, and the coach chat runs
on the real model (with a daily limit). How it is hosted, and why not on
GCP, is [below](#where-it-runs).

![A live session: balls landing on the range as they are hit, the last shot and carry per club](docs/img/live-session.gif)

*The live session page while a simulated launch monitor hits balls. Each
shot travels device → API → outbox → Pub/Sub → flight model → Postgres
NOTIFY → this page. Locally, a stored shot is processed in a median of
about 160 ms (p95 about 250 ms, 134 shots). The live demo opens a session
that was hit earlier, so its page fills at once; this recording is what
watching looks like while the shots are still coming in.*

## The AI coach

![Asking the coach to compare two sessions: it thinks, calls two tools shown as cards, answers in plain text, and a table drawn from the tool results shows the change per club](docs/img/coach-chat.gif)

*A real answer from the model. A suggested question; the coach lists the
golfer's sessions and compares the last two through its tools, shown as
cards while they run; the table under the answer comes from the tool
results, not from the model's text. "New chat" starts over.*

Two AI features, built as backend engineering rather than a prompt behind
an endpoint.

**A tool-calling agent, written from scratch in Go.** The "Ask the coach"
panel runs an agent loop in the API ([`internal/chat/agent.go`](internal/chat/agent.go)):
call the model, run the tools it asks for (concurrently, each with a
timeout), feed the results back, repeat until it answers in text. No agent
framework; the loop is about 150 lines and every limit in it is tested.

- **Five read-only tools** over the golfer's data: `list_sessions`,
  `get_session_summary`, `get_club_stats`, `compare_sessions`, `get_shots`.
- **The model cannot reach another athlete's data.** The athlete id is
  not a tool argument. It comes from a signed chat token and is bound in
  code, so the model can only name sessions, and other athletes' sessions
  answer "not found".
- **Bounded on every axis:** at most six model calls per answer, the last
  one offered no tools so it has to reply in text; a cost ceiling per
  answer, a context ceiling per conversation, daily question and cost
  limits per athlete, timeouts per model call and per tool.
- **Streamed as it works.** Over Server-Sent Events the page shows the
  coach thinking, a card for each tool call, then the answer. The tables
  and charts under an answer are drawn from the tool results, never from
  the model's text, so the numbers on screen are the database's.
- **Resumable and auditable.** History is append-only in Postgres (a
  trigger rejects updates and deletes), with model, tokens and cost on
  every call.
- **Tested without a model, evaluated with one.** A scripted fake model
  drives the loop in unit tests (limits, tool errors, timeouts,
  transcript validity). `make eval` runs a small question set against the
  real model and checks that it picked a fitting tool, quoted the real
  numbers, answered in short plain text and never mentioned another
  athlete's data.

**Coaching notes when a session closes.** The close event reaches a
consumer, which asks the model for notes held to a per-session JSON
schema, then validates them again on our side (no clubs that were never
hit, no drill that repeats the issue). Prompts are versioned files; every
summary is stored with its prompt version, model and cost. A refusal is a
permanent failure and goes to the dead-letter topic at once instead of
being paid for five times.

**Observable like the rest of the system.** Each answer is a trace: one
span per model call carrying tokens and cost (OpenTelemetry GenAI
attributes) and one per tool call, so a slow or expensive answer shows
where the time and money went.

Without `OPENAI_API_KEY` both features use offline fakes, so everything
runs and tests without an account.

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
- **Coach.** Notes when a session closes, and a chat agent that answers
  questions about all of a golfer's sessions ([above](#the-ai-coach)).
- **Trace.** OpenTelemetry follows a shot across both services and the
  queue: from the HTTP request, through the outbox and Pub/Sub, to the
  stored metrics. Log lines carry the trace id.

![The shot log on the watch page filling in live, ten shots per page](docs/img/shot-log.gif)

*Below the range, the shot log fills in as shots are processed. It pages
ten at a time and stays put while you read an older page.*

## Architecture

![Architecture: devices post shots to ingest-api, which writes the shot and an outbox row in one transaction; the processor relays outbox rows to Pub/Sub, computes flight metrics and NOTIFYs Postgres; the live hub LISTENs and streams to watch pages over SSE; messages that fail five times go to a dead-letter topic.](docs/img/architecture.svg)

Two services: `ingest-api` (HTTP, read side and live streams) and
`processor` (outbox relay and event consumers). They share PostgreSQL and
talk through Pub/Sub, which runs as the official emulator locally. On the
hosted demo the same services use Vercel Queues instead ([below](#where-it-runs)).

## Where it runs

The code is written for GCP; the public demo runs on free tiers. Both are
real deployments of the same binaries.

| | Target: GCP | Public demo |
|---|---|---|
| API | Cloud Run, scales to zero | Vercel Go runtime |
| Processor | Cloud Run, one always-on instance | Vercel daemon from the same Dockerfile |
| Broker | Pub/Sub, ordered, dead-letter policy | Vercel Queues through [`internal/platform/vqueue`](internal/platform/vqueue/client.go) |
| Postgres | Cloud SQL, through the connector socket | Neon, unpooled connection |
| Secrets | Secret Manager | project environment variables |
| Defined in | [Terraform](deploy/terraform), validated in CI, not applied | [`vercel.json`](vercel.json) |
| Cost when idle | Cloud SQL and the processor bill every month | nothing |

**Why not GCP for the demo.** A demo is looked at in bursts and should
stay up for months for free. On GCP the floor is never zero: Cloud SQL
runs all the time, and the processor has to, because it polls the outbox
and holds streaming pulls open. So the deployment the code targets is
written as Terraform and checked in CI, one `terraform apply` away, and
the demo runs where idle costs nothing. The full reasoning is in
[ADR 0017](docs/adr/0017-host-the-public-demo-on-vercel-and-neon.md).

**What the swap cost.** One adapter and one switch (`BROKER=pubsub|vercel`
in the processor). The relay and the consumers depend on two small
interfaces, so they did not change. Vercel Queues has no ordering keys
and no dead-letter policy: the consumers already tolerate out-of-order
shots, and the adapter dead-letters on its own after five attempts, so
the behaviour matches. The database needed one change: hosts like Neon
put a pooler in `DATABASE_URL`, and LISTEN/NOTIFY needs a direct
connection, so the services prefer `DATABASE_URL_UNPOOLED` when it is set.

**Kept within free limits.** The processor's free hours last about half a
month around the clock, so it runs only while the demo is being shown:
`make demo-on`, `make demo-off`. While it is off the pages, stored
sessions and chat still work, and new shots wait in the outbox until it
starts again, which is what the outbox is for.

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
| A trace stops at the outbox: the request is long finished when the relay publishes | The W3C `traceparent` is stored in the outbox row's attributes and continued by the consumer; each relay batch links to the requests it serves instead of pretending to be their child | [`internal/ingest`](internal/ingest/service.go), [`consume.go`](internal/platform/pubsub/consume.go), [ADR 0016](docs/adr/0016-opentelemetry-traces-carried-through-the-outbox.md) |
| Deploys must not hang on open streams | Streams end on shutdown; the server drains in-flight requests on SIGTERM | [`internal/ingestapi`](internal/ingestapi/ingestapi.go), [`httpx/server.go`](internal/platform/httpx/server.go) |

The stack is deliberately plain: the standard library's `net/http`,
`pgx` with `sqlc`-generated queries, `goose` migrations and `slog`. The
watch page is a single HTML file embedded in the binary, with no frontend
build.

## Run it locally

You need Go 1.27+ and Docker.

```sh
make up              # PostgreSQL, Pub/Sub emulator and Jaeger, then migrations
make run-api         # terminal 1: ingest-api on :8080
make run-processor   # terminal 2: relay + consumer on :8081
make demo            # terminal 3: fake launch monitor; prints a watch link
```

Coaching notes appear when the demo closes its session, and the printed
link includes a chat token, so the page also shows "Ask the coach". Both
use offline fakes unless the processor and the API have `OPENAI_API_KEY`
set; the model defaults to `gpt-6-luna` (see `.env.example`). `make eval`
checks the chat against the real model (opt-in, costs a few cents).

Open the printed link to watch the session. Traces of every request and
message are at http://localhost:16686 (Jaeger). To change what gets hit:

```sh
make demo DEMO_ARGS="-shots 60 -interval 1s -clubs pw,9i,7i,5i,3w,dr"
```

## API

The full description is [`openapi/openapi.yaml`](openapi/openapi.yaml)
(OpenAPI 3.1), also served by every deployment:
[shotline-alpha.vercel.app/openapi.yaml](https://shotline-alpha.vercel.app/openapi.yaml).
It is written by hand, and CI keeps it true: a test compares it with the
routes the service mounts, in both directions, and Redocly lints it
([ADR 0018](docs/adr/0018-hand-written-openapi-checked-against-the-routes.md)).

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
| `GET /openapi.yaml` | none | This API's OpenAPI description |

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
messages. CI runs them on every pull request, with the linters, a check
that generated code and modules are up to date, `terraform validate`,
and a lint of the OpenAPI description plus a test that it names exactly
the routes the API serves.

`make load` runs a k6 load test: 50 launch monitors at once. Shot writes
stay at 7.6 ms p95, and the first run found the real limit further back:
the outbox relay tops out near 100 messages a second, 30 to 40 times what
a full range of real golfers sends. The numbers, and the fix kept for
when it is needed, are in [docs/load-test.md](docs/load-test.md).

## Layout

```
cmd/
  ingest-api/    HTTP API, read side and live streams
  processor/     outbox relay and event consumers
  shotctl/       operator CLI: migrate, create-device, replay-dlq
  simulator/     fake launch monitor for demos
  server/        the API's entry point on the hosted demo (same code as ingest-api)
internal/
  ingest/        sessions and shots, validation, idempotency
  ingestapi/     the API's wiring, shared by cmd/ingest-api and cmd/server
  outbox/        relay from the outbox table to the broker
  processor/     consumers: shot metrics, coaching when a session closes
  physics/       ball-flight model
  units/         mph, yards and SI conversions
  stats/         read queries and pagination
  live/          LISTEN/NOTIFY hub, SSE, watch page
  coach/         session coaching summaries
  chat/          coach chat: agent loop, tools, history, HTTP
  auth/          device keys and signed tokens
  events/        message contracts between services
  messaging/     consumer contract and dead-letter rules both brokers share
  demo/          landing page and the /demo link of the hosted demo
  platform/      config, HTTP plumbing, Postgres, Pub/Sub, Vercel Queues, logging, tracing
openapi/         the OpenAPI description, embedded and served
db/              migrations and sqlc queries
deploy/terraform GCP deployment: Cloud Run, Cloud SQL, Pub/Sub, Secret Manager
loadtest/        k6 load test
```

## Status

Done: ingest, event pipeline with dead-lettering, flight model, read API,
live streaming and the watch page, AI coaching summaries, coach chat,
OpenTelemetry tracing, CI, a load test, the hosted demo and Terraform for
GCP, and an OpenAPI description checked against the routes.

The phases are in
[docs/plan.md](docs/plan.md), and every significant decision has an
[ADR](docs/adr/README.md).

## How it was built

I was new to Go when I started this. I built it with an AI coding assistant
as a pair, and I documented how: who made which decisions, how the AI's
output was checked, and every mistake it made along the way. See
[docs/ai-workflow.md](docs/ai-workflow.md) and the raw
[docs/ai-log.md](docs/ai-log.md).
