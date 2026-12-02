# 7. One LISTEN connection, fan-out per session, drop slow subscribers

- Status: Accepted
- Date: 2026-12-02

## Context

The processor signals each processed shot with Postgres `NOTIFY`. Opening one database connection per watcher would not scale, and one slow browser must not delay the others.

## Decision

A hub in `ingest-api` holds a single `LISTEN` connection, taken out of the pool for good, and routes each notification to the subscribers of that session. Each subscriber has a 16-event buffer. A subscriber whose buffer is full is dropped (its channel closed) instead of waited for. The listener reconnects with capped exponential backoff.

## Consequences

- Database connections do not grow with the number of watchers.
- A slow client is disconnected rather than slowing everyone; it reconnects and catches up (ADR 0009).
- Notifications sent while the listener is reconnecting are lost; the catch-up on connect covers that gap.
- `NOTIFY` is per database, so with several API instances each runs its own listener, which is what we want.

## Alternatives considered

- **Block on slow subscribers.** One stalled tab would delay every watcher.
- **Pub/Sub subscription per API instance.** Works, but adds topology for something Postgres already does.
