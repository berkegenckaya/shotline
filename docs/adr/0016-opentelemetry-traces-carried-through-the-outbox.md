# 16. OpenTelemetry traces carried through the outbox

- Status: Accepted (traces); metrics deferred
- Date: 2026-12-02, accepted 2026-12-03

## Context

A shot crosses two services and three hops before it reaches a watch page:
HTTP request → outbox row → relay → Pub/Sub → consumer → Postgres NOTIFY →
SSE. Logs show each hop on its own; when a shot is slow or lost, nothing
ties the hops together. The same goes for coaching and chat calls, whose
latency is mostly a model's.

The outbox breaks ordinary propagation: the request that writes the event
has finished long before the relay publishes it, from another goroutine,
possibly on another instance.

## Decision

- **OpenTelemetry** for traces and metrics: the vendor-neutral standard,
  exported over OTLP. Locally a Jaeger container receives it; on Google
  Cloud the same OTLP export goes to Cloud Trace and Cloud Monitoring.
  Without `OTEL_EXPORTER_OTLP_ENDPOINT` nothing is exported, so tests and
  a bare `make run-api` need no collector.
- **Trace context is stored in the outbox row.** When the event is written,
  the current context is injected as W3C `traceparent` into the row's
  `attributes` (the column already exists and becomes the Pub/Sub message
  attributes). `Consume` extracts it before calling the handler, so the
  consumer's span continues the request's trace. The relay's own publish
  span links to it rather than parenting it: one relay batch serves many
  requests.
- **Instrumented, not hand-timed:** `otelhttp` for the HTTP servers, spans
  around each consumer, each outbox batch, each model call and each tool
  call. Model spans carry tokens, cost and model name.
- **A few metrics that answer questions:** request latency by route (from
  `otelhttp`), shot processing lag (capture to metrics stored), outbox
  backlog, model cost by feature.
- Trace ids are added to log lines, so a log entry leads to its trace.

## Consequences

- One trace shows a shot end to end, across both services and the queue.
- New direct dependencies: the OpenTelemetry API, SDK, OTLP exporters and
  `otelhttp`. They are already in the module graph through the Pub/Sub
  client, so the build grows little.
- Sampling is left at the default (always) for now; at real traffic it
  would become parent-based ratio sampling.

## Alternatives considered

- **Pub/Sub client's built-in tracing.** It propagates through its own
  message attributes, but only from the publisher it wraps: here that is
  the relay, so traces would start at the relay and miss the request.
- **Cloud Trace exporter directly.** Ties the code to one backend; OTLP
  reaches the same place and works locally with Jaeger.
- **Logs only, with a correlation id.** Cheaper, but gives no timing
  breakdown and no view across hops without a log query per step.

## Status of the decision (2026-12-03)

Traces are in place as decided: HTTP spans named by route, the
traceparent carried in outbox attributes, a relay span per batch linking
to the requests it serves, consumer spans continuing them, model and tool
spans with tokens and cost (GenAI attribute names), and trace ids on log
lines in the fields Cloud Logging links to Cloud Trace. One trace shows a
shot from the HTTP request to the stored metrics, and a session's close
down to the coaching call.

Metrics are deferred to the deployment phase. Locally nothing would
receive them (Jaeger takes traces only), and the numbers that matter are
already on spans and log lines; they become metrics once Cloud
Monitoring is there to chart and alert on them.

