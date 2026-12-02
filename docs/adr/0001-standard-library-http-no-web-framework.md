# 1. Standard library HTTP, no web framework

- Status: Accepted
- Date: 2026-12-02

## Context

The API needs routing with path parameters, middleware (request ids, access logs, panic recovery) and graceful shutdown. Go 1.22 added method and wildcard patterns to `net/http`'s `ServeMux`.

## Decision

Use `net/http` with `ServeMux` patterns such as `GET /v1/sessions/{id}/shots`, and a handful of small middlewares in `internal/platform/httpx`.

## Consequences

- No framework to learn or upgrade; handlers are plain `http.Handler`s that any Go developer reads.
- A little code is ours to own: middleware chaining, JSON helpers, problem+json errors. It is about 300 lines.
- `http.ResponseController` gives SSE handlers `Flush` through our response wrapper via `Unwrap`.

## Alternatives considered

- **A router or framework (chi, Echo, Gin).** Useful before Go 1.22; now mostly adds a dependency for features we do not use.
