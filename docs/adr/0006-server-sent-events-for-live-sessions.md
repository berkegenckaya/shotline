# 6. Server-Sent Events for live sessions

- Status: Accepted
- Date: 2026-12-02

## Context

Watchers need shots pushed to them as they are processed. Traffic is one-way, from server to browser.

## Decision

Stream with Server-Sent Events from `GET /v1/sessions/{id}/live`.

## Consequences

- Plain HTTP: works through proxies and load balancers, needs no extra library, and is easy to test with `httptest`.
- The browser's `EventSource` reconnects by itself.
- `EventSource` cannot send headers, which shapes authentication (ADR 0008).
- Heartbeats every 15 s keep idle connections open; streams end on server shutdown so deploys do not wait for them.

## Alternatives considered

- **WebSockets.** Two-way, which is not needed; needs a library and its own reconnection logic.
- **Polling.** Simple, but either slow or wasteful.
