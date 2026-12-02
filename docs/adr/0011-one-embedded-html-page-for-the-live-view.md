# 11. One embedded HTML page for the live view

- Status: Accepted
- Date: 2026-12-02

## Context

A live view makes the system tangible, but this is a backend project. A frontend toolchain would add a build, dependencies and a second deploy.

## Decision

The watch page is a single dependency-free HTML file with inline CSS and JavaScript, embedded in the `ingest-api` binary with `go:embed` and served at `GET /watch/{id}`.

## Consequences

- No frontend build or deploy; the page ships with the API.
- The page only consumes the public SSE stream, so it could be replaced by any client.
- Everything is rendered with `textContent` and `setAttribute`, never as markup.
- Fine for one page; a larger UI would warrant a proper frontend project.

## Alternatives considered

- **A React (or similar) app.** More tooling than one page justifies.
