# 4. Idempotency at both ends

- Status: Accepted
- Date: 2026-12-02

## Context

Devices retry on flaky gym Wi-Fi, and Pub/Sub plus the outbox deliver at least once. Both can cause duplicates.

## Decision

- **API:** every write accepts an `Idempotency-Key` (required for shots). The key is stored with a hash of the method, path and body, and the exact response bytes. A retry with the same key replays the stored response; the same key with a different request is a 422.
- **Consumers:** each consumer records `(consumer, event_id)` in `processed_messages` in the same transaction as its work. A duplicate commits nothing and is acknowledged.

## Consequences

- Retries are safe end to end: a shot is stored once and processed once.
- Stored responses are raw bytes, not `jsonb`, because `jsonb` reorders keys and a replay must be byte-identical. This was found by testing, then fixed with a new migration.
- A `(session_id, seq)` unique constraint also stops two different keys from recording the same shot.

## Alternatives considered

- **Rely on the unique constraint alone.** Prevents duplicate rows but gives the retrying client an error instead of the original response.
