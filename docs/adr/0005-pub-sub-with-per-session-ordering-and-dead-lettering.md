# 5. Pub/Sub with per-session ordering and dead-lettering

- Status: Accepted
- Date: 2026-12-02

## Context

Shots of one session should be processed in order, while sessions are independent. Some messages can never succeed (malformed payload, impossible physics) and must not block others or retry forever.

## Decision

- Use the session id as the Pub/Sub ordering key.
- Retry failed messages with exponential backoff (1 s to 60 s), then move them to a dead-letter topic after 5 attempts.
- `shotctl replay-dlq` republishes dead-lettered messages to their original topic once the cause is fixed.
- Bound in-flight messages with `MaxOutstandingMessages` instead of a separate worker pool.

## Consequences

- Order holds within a session; different sessions are processed in parallel.
- Replays are safe because consumers are idempotent (ADR 0004).
- Ordering means one stuck message delays its own session until it is dead-lettered. This trade-off is accepted.

## Alternatives considered

- **One global order.** Serialises everything for no benefit.
- **No ordering.** Simpler, but a session's events could be handled out of order.
