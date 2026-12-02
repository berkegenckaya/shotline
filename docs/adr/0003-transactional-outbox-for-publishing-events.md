# 3. Transactional outbox for publishing events

- Status: Accepted
- Date: 2026-12-02

## Context

Recording a shot must also publish a `ShotRecorded` event. The database and Pub/Sub cannot share a transaction: publishing first can announce a shot that was never stored, and storing first can lose the event if the process dies in between.

## Decision

Write the event to an `outbox` table in the same transaction as the shot. A relay in the processor claims unpublished rows with `FOR UPDATE SKIP LOCKED`, publishes them, and marks them published. If publishing an event fails, later events with the same ordering key are held back.

## Consequences

- No lost events and no events for shots that do not exist.
- Delivery is at least once: a relay that dies after publishing but before marking will publish again, so consumers must deduplicate (ADR 0004).
- Several relays can run at once without publishing the same row.
- Adds polling latency (200 ms by default) and a table to clean up (published rows older than 7 days are deleted).

## Alternatives considered

- **Publish inside the request.** Dual-write problem described above.
- **Change data capture from the WAL.** Avoids polling, but needs extra infrastructure that is not justified at this size.
