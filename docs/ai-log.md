# AI log

A running, unedited-after-the-fact log of where the AI assistant (Claude Code) was
wrong, over-reached, or needed correcting while building this project. Entries are
added as they happen. The polished write-up lives in [ai-workflow.md](ai-workflow.md).

| Date | Step | What the AI did | Caught by | Fix |
|---|---|---|---|---|
| 2026-12-02 | planning | Estimated the project at "2-3 days", then produced a scope closer to 7-10 days | Re-reading the plan | Scope split into an MVP cut-off and later phases |
| 2026-12-02 | skeleton | Added an `intEnv` config helper that nothing used yet | Self-review before lint | Removed; add helpers when a caller exists |
| 2026-12-02 | skeleton | Wrote the sqlc nullable-timestamp override as `type: "*time.Time"`, which is not valid sqlc config | Review of sqlc docs | Use `type: Time` + `pointer: true` |
| 2026-12-02 | skeleton | Compared a recovered panic value with `==` against `http.ErrAbortHandler` | `golangci-lint` (errorlint) | `errors.As`-style check via type assertion + `errors.Is` |
| 2026-12-02 | learning | While teaching, said the buffered `errCh` in `httpx.Serve` prevents a leak on startup failure; in fact the main goroutine is already receiving in `select` then. The buffer matters on the early-return path when `Shutdown` fails | Owner's quiz answer prompted a re-check | Corrected explanation; comment in code kept accurate |
| 2026-12-02 | ingest | Stored idempotent responses in a `jsonb` column, so replays were semantically equal but not byte-identical (jsonb reorders keys) | Manual curl test of a retried request | Migration 00002 switches the column to `bytea` (new migration rather than editing an applied one) |
| 2026-12-02 | physics | Set the backspin axis to -z, which made Magnus lift point down (drivers "carried" 63 m with a 3 m apex) | Probe run against PGA Tour average launch data | Axis +z (z × x = +y); tests now pin carry against reference shots and check curve direction |
| 2026-12-02 | stats | Assumed sqlc would type `stddev_samp`/`avg` over nullable input as nullable; it generated plain `float64`, so a club with one shot (NULL stddev) would have failed at scan time. A first draft of the query also carried a leftover junk line | Reading the generated struct before writing the service | `coalesce(..., 0)` plus a `smash_shots` count in SQL; the service maps "undefined" back to null |
| 2026-12-02 | live | Hard-coded the SSE `ready` event's shot count as 0 in the first draft | Self-review before running anything | Count shots as they are sent |
| 2026-12-02 | live | Imported the `processor` package into ingest-api just for the NOTIFY channel name, pulling the flight model into the API binary | Self-review of the wiring | Channel name moved to `events`, the cross-service contract package; `go list -deps` confirms the API no longer depends on processor/physics |
| 2026-12-02 | demo | Restarted the API during a live demo while LIVE_TOKEN_SECRET was unset, so the random per-process secret changed and the open watch page's token stopped working — the exact failure the startup warning describes | The open page could no longer reconnect | Makefile exports a fixed local-only secret; a later headless check confirmed a page survives an API restart |
| 2026-12-02 | demo | Placed dispersion distance labels at the arc ends, where the farthest one was clipped by the chart edge | Screenshot review | Labels moved onto the target line |
| 2026-12-02 | demo | Set SVG presentation attributes to CSS variables (`fill="var(--turf)"`), which SVG attributes do not resolve | Self-review before the first render | Literal colours in attributes; variables only inside `style` |
| 2026-12-02 | coaching | Filtered clubs with `cardinality(@clubs) = 0`; pgx sends a nil slice as NULL and `cardinality(NULL)` is NULL, so every session looked empty. The "short session is skipped" test passed for the wrong reason | The consumer's happy-path integration test | `coalesce(cardinality(...), 0)`, as a separate `fix(db)` commit; the skip test now also checks the shot count |
| 2026-12-02 | coaching | Named a test "a refusal goes straight to the dead-letter topic", but `Consume` nacks every error, so a refusal is retried five times first | Reading `Consume` while wiring the consumer | Test renamed to what it checks; the limitation is in ADR 0014 and the fix is planned |
| 2026-12-02 | coaching | Chained `go test ... \| tail` and `git commit` with `&&`; the pipe hid a failing test build (a local toolchain problem, not the code), so the commit went through unverified | Reading the output after the commit | Re-ran with the right SDK path and `set -o pipefail`; the commit turned out correct |
| 2026-12-02 | coaching | The shutdown test counted subscribers the instant its own stream ended, while other streams were still unsubscribing on their goroutines; the new test's extra streams exposed the race | The live package's tests | Wait (bounded) for every stream to unsubscribe |
| 2026-12-02 | coaching | Notes began with the club's name, which the card already prints in bold ("Pitching wedge. Pitching wedge was...") | Screenshot of the watch page | Fake coach and prompt v1 drop the name |
| 2026-12-02 | coaching | Committed `fake.go` without running the linter; it was not gofmt-formatted | `golangci-lint` on the next commit | Formatted in the following commit |
