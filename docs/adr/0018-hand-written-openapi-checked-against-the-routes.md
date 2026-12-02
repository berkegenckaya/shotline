# 18. A hand-written OpenAPI description, checked against the routes

- Status: Accepted
- Date: 2026-12-03

## Context

The API was described only by a table in the README. Clients (a device
firmware team, a mobile app, an evaluator with an API viewer) need the
request and response shapes, the units, the credentials and the errors,
in a format their tools read.

A description is only useful while it is true. The usual ways to keep it
true are generating it from code (annotations), or generating code from
it (server stubs). Both add a tool and a dependency to every handler.

## Decision

- Write `openapi/openapi.yaml` (OpenAPI 3.1) by hand, from the handlers.
- Embed it and serve it at `GET /openapi.yaml`, so every deployment
  describes the code it runs.
- Check it two ways in CI:
  - a Go test registers every route on a recording router
    (`httpx.Router`) and compares `METHOD /path` with the description in
    both directions;
  - Redocly lints it against its recommended rules, with the exceptions
    and their reasons in `openapi/redocly.yaml`.

## Consequences

- No generator, no annotations in handlers, no new runtime dependency;
  the handlers stay plain `net/http`.
- A route added, removed or renamed without updating the description
  fails CI.
- Schemas are not checked against real responses: a renamed JSON field
  would pass. The next step, if it is needed, is a test that validates
  responses from the integration tests against the schemas.
- The two Server-Sent Event streams are described in prose with linked
  schemas; OpenAPI 3.1 has no way to attach a schema to each event.

## Alternatives considered

- **Generate the description from code annotations.** Comments become a
  second, untyped language in every handler, and nothing checks them
  either.
- **Generate server code from the description.** Strong typing at the
  edge, but every handler would be rewritten around generated interfaces
  for an API that is already built and tested.
