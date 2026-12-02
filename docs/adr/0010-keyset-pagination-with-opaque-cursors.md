# 10. Keyset pagination with opaque cursors

- Status: Accepted
- Date: 2026-12-02

## Context

Session shot lists can be long and grow while being read.

## Decision

Paginate with `WHERE seq > :after ORDER BY seq LIMIT :n+1` on the `(session_id, seq)` index. The extra row tells whether there is a next page without a `COUNT`. Cursors are base64 so clients treat them as opaque. The watch page applies the same idea to its shot log: a page is anchored to the shot at its top, not to an offset.

## Consequences

- Every page costs the same, however deep.
- Rows do not shift between pages when new shots arrive.
- No jumping to page N; not needed for this data.

## Alternatives considered

- **`LIMIT`/`OFFSET`.** Gets slower with depth and skips or repeats rows while a session is live.
