-- name: MarkMessageProcessed :execrows
-- Returns 0 rows when this consumer already handled the event: the caller
-- then skips the work. Runs in the same transaction as the work itself.
INSERT INTO processed_messages (consumer, message_id) VALUES ($1, $2)
ON CONFLICT DO NOTHING;

-- name: InsertShotMetrics :exec
INSERT INTO shot_metrics (
    shot_id, carry_m, total_m, apex_m, lateral_m, flight_time_s, smash_factor, model_version
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8);

-- name: IncrementSessionShotCount :exec
INSERT INTO session_summaries (session_id, shot_count) VALUES ($1, 1)
ON CONFLICT (session_id) DO UPDATE
SET shot_count = session_summaries.shot_count + 1, updated_at = now();

-- name: Notify :exec
-- Delivered to listeners only when the transaction commits.
SELECT pg_notify(sqlc.arg(channel)::text, sqlc.arg(payload)::text);
