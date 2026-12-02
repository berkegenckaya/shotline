# shotline

Launch monitor shot-data backend in Go: ingest-api + processor, PostgreSQL transactional outbox → GCP Pub/Sub, idempotent consumers, DLQ, SSE live sessions, OpenTelemetry, Cloud Run.

## Working rules
- The owner is learning Go through this project. Explain each new Go concept (in Turkish) before or while using it, and leave parts like tests and handlers for him to write when asked.
- Mature over flashy: stdlib `net/http`, `pgx/v5` + `sqlc`, `goose`, `slog`. Add no framework or dependency without a short reason (write an ADR in `docs/adr/` for significant decisions).
- Every exported behavior gets tests; integration tests use testcontainers-go; run with `-race`.
- Small, honest commits in logical steps. Never rewrite or backdate history.
- No third-party company names or branding in code, docs, or commit messages.
