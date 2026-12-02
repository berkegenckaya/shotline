# Load test

`make load` runs [loadtest/shots.js](../loadtest/shots.js) with k6: 50 bays
at once (ramp 15s, hold 30s, ramp down 10s), each opening a session,
sending 12 shots a few hundred milliseconds apart and closing it. It
needs `make run-api` and `make run-processor` running.

## First run (2026-12-03, laptop, everything local)

| | |
|---|---|
| Requests | 7,392 at 128/s, 0 failed |
| Shot write, p95 / p99 | 7.6 ms / 11.5 ms (budget 150 / 400 ms) |
| Outbox rows pending when the run ended | 1,548 |
| Drain rate after the run | ~100 rows/s, empty 20 s later |

**The API is not the limit; the relay is.** Shots came in at ~115/s, and
the relay publishes about 100/s, so the backlog grew for as long as the
load lasted, and so did the delay before a shot reached the watch page.

Why: `PublishBatch` publishes one row, waits for Pub/Sub to accept it,
then moves to the next. The client library holds each message for up to
10 ms hoping to batch it with others, and nothing else is coming, since
the relay is waiting. One message per ~10 ms is ~100/s.

**Planned fix:** publish every row of a batch before waiting on any
result. Order is kept, since the client keeps publish order per ordering
key, and a failure still holds back later rows of its key. Throughput
then scales with the batch size, not with the round trip.

The fix is planned, not done. Run `make load` again after it, and compare
the backlog with this table.
