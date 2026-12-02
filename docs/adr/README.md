# Architecture decision records

Short records of significant decisions: the context, what was decided, and what it costs. Proposed ones describe work that is planned but not built yet.

| ADR | Decision | Status |
|---|---|---|
| [0001](0001-standard-library-http-no-web-framework.md) | Standard library HTTP, no web framework | Accepted |
| [0002](0002-sqlc-and-pgx-instead-of-an-orm.md) | sqlc and pgx instead of an ORM | Accepted |
| [0003](0003-transactional-outbox-for-publishing-events.md) | Transactional outbox for publishing events | Accepted |
| [0004](0004-idempotency-at-both-ends.md) | Idempotency at both ends | Accepted |
| [0005](0005-pub-sub-with-per-session-ordering-and-dead-lettering.md) | Pub/Sub with per-session ordering and dead-lettering | Accepted |
| [0006](0006-server-sent-events-for-live-sessions.md) | Server-Sent Events for live sessions | Accepted |
| [0007](0007-one-listen-connection-fan-out-per-session-drop-slow-subscribers.md) | One LISTEN connection, fan-out per session, drop slow subscribers | Accepted |
| [0008](0008-signed-session-scoped-watch-tokens.md) | Signed, session-scoped watch tokens | Accepted |
| [0009](0009-resend-the-whole-session-on-every-re-connect.md) | Resend the whole session on every (re)connect | Accepted |
| [0010](0010-keyset-pagination-with-opaque-cursors.md) | Keyset pagination with opaque cursors | Accepted |
| [0011](0011-one-embedded-html-page-for-the-live-view.md) | One embedded HTML page for the live view | Accepted |
| [0012](0012-store-si-units-convert-at-the-edges.md) | Store SI units, convert at the edges | Accepted |
| [0013](0013-cloud-run-for-deployment.md) | Cloud Run for deployment | Accepted, not applied (see 0017) |
| [0014](0014-ai-coaching-summary-runs-asynchronously.md) | AI coaching summary runs asynchronously | Accepted |
| [0015](0015-coach-chat-agent-loop-hosted-in-the-service.md) | Coach chat: an agent loop hosted in the service | Accepted |
| [0016](0016-opentelemetry-traces-carried-through-the-outbox.md) | OpenTelemetry traces carried through the outbox | Accepted |
| [0017](0017-host-the-public-demo-on-vercel-and-neon.md) | Host the public demo on Vercel and Neon | Accepted |
| [0018](0018-hand-written-openapi-checked-against-the-routes.md) | A hand-written OpenAPI description, checked against the routes | Accepted |
