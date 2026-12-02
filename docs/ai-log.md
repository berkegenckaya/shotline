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
