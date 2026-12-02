-- +goose Up
-- A session's coaching summary has a lifecycle (pending until the session
-- closes, then ready or skipped), and every model call is costed. Tokens,
-- cost and latency are stored with the summary they paid for.
ALTER TABLE session_summaries
    ADD COLUMN status         text NOT NULL DEFAULT 'pending'
                              CHECK (status IN ('pending', 'ready', 'skipped')),
    ADD COLUMN input_tokens   integer,
    ADD COLUMN output_tokens  integer,
    ADD COLUMN cost_usd       double precision,
    ADD COLUMN latency_ms     integer;

-- +goose Down
ALTER TABLE session_summaries
    DROP COLUMN latency_ms,
    DROP COLUMN cost_usd,
    DROP COLUMN output_tokens,
    DROP COLUMN input_tokens,
    DROP COLUMN status;
