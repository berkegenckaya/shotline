# shotline

Launch monitor shot-data backend in Go: ingest-api + processor, PostgreSQL transactional outbox → GCP Pub/Sub, idempotent consumers, DLQ, SSE live sessions, OpenTelemetry, Cloud Run.

## Working rules
- The owner is learning Go through this project. Explain each new Go concept (in Turkish) before or while using it, and leave parts like tests and handlers for him to write when asked.
- Mature over flashy: stdlib `net/http`, `pgx/v5` + `sqlc`, `goose`, `slog`. Add no framework or dependency without a short reason (write an ADR in `docs/adr/` for significant decisions).
- Every exported behavior gets tests; integration tests use testcontainers-go; run with `-race`.
- One logical change per commit, each one building on its own. Conventional Commits: `type(scope): imperative summary` (types: feat, fix, test, docs, build, ci, refactor, chore; scope = package or area), body says why. Never backdate commits or rewrite history that has been pushed.
- No third-party company names or branding in code, docs, or commit messages.
