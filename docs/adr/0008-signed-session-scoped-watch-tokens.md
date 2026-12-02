# 8. Signed, session-scoped watch tokens

- Status: Accepted
- Date: 2026-12-02

## Context

`EventSource` cannot send an `Authorization` header. Device API keys can write shots, so they should never end up in a browser or on a screen in the gym.

## Decision

`POST /v1/sessions/{id}/watch-token` (device key required) returns a token that grants read access to one session for one hour, plus a link to the watch page. The token is the session id and expiry, signed with HMAC-SHA256, and travels in the query string.

## Consequences

- Any instance verifies a token without a database lookup, as long as all instances share `LIVE_TOKEN_SECRET`. Without it, each process uses a random secret and logs a warning. Locally the Makefile sets a fixed development secret.
- Signatures are compared in constant time, and every failure returns the same error.
- Tokens cannot be revoked before they expire; the short lifetime is the mitigation.
- Because the token is in the URL, the watch page is served with `Referrer-Policy: no-referrer` and a CSP that allows no outside resources.

## Alternatives considered

- **Device key in the query string.** Leaks a write credential.
- **Cookies.** Needs a login flow the product does not have.
- **Stored random tokens.** Revocable, but every stream start costs a database lookup.
