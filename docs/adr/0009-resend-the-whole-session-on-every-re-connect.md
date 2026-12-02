# 9. Resend the whole session on every (re)connect

- Status: Accepted
- Date: 2026-12-02

## Context

A watcher that reconnects must not miss anything. The standard SSE answer is `Last-Event-ID`: resume after the last event seen. But shots are sometimes processed out of order (retries, dead-letter replays), so "everything after shot N" can miss late metrics for an earlier shot.

## Decision

On every connect, subscribe to the hub first, then send every shot of the session, then a `ready` event, then live shots. Clients upsert shots by id.

## Consequences

- Always correct, including after retries and replays.
- A shot processed during the catch-up can arrive twice, never zero times; upserting makes that harmless.
- Costs a few hundred small rows per reconnect, which is cheap for a session.

## Alternatives considered

- **`Last-Event-ID` resume.** Less data, but wrong in the out-of-order cases above.
- **Read, then subscribe.** Loses shots processed in between.
