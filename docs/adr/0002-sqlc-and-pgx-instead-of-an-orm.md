# 2. sqlc and pgx instead of an ORM

- Status: Accepted
- Date: 2026-12-02

## Context

Most of the interesting logic lives in SQL: `FOR UPDATE SKIP LOCKED`, keyset pagination, percentiles, `LISTEN/NOTIFY`. Queries need to be readable as SQL and checked before runtime.

## Decision

Write queries in `db/queries/*.sql`; generate type-safe Go with `sqlc`; run them with `pgx/v5`. Migrations are plain SQL run by `goose` and embedded in the binary.

## Consequences

- Queries are reviewed as SQL, and a schema change that breaks one fails at generation time.
- sqlc cannot infer everything. It types an aggregate over nullable input as non-null, so such queries return a 0 plus a count, and the service maps that back to null (see `AthleteClubStats`).
- Dynamic queries (arbitrary filters) would need hand-written code; none are needed so far.

## Alternatives considered

- **An ORM (GORM, ent).** Hides exactly the SQL this project relies on.
- **Hand-written `pgx` code everywhere.** Same SQL, but no compile-time checking of columns and types.
