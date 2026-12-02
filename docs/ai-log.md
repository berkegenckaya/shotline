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
