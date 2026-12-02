-- name: GetAthlete :one
SELECT * FROM athletes WHERE id = $1;

-- name: CountSessionMetrics :one
-- Shots of the session whose metrics are stored. The close event can arrive
-- before the last shots are processed; the coach waits until this matches.
SELECT count(m.shot_id)::integer
FROM shots s JOIN shot_metrics m ON m.shot_id = s.id
WHERE s.session_id = $1;

-- name: ClubLines :many
-- Per-club numbers for the coach. With in_session = true: this session.
-- With in_session = false: the athlete's other sessions, limited to clubs.
SELECT
    s.club,
    count(*)::integer                                               AS shots,
    avg(m.carry_m)::float8                                          AS carry_avg,
    percentile_cont(0.1) WITHIN GROUP (ORDER BY m.carry_m)::float8  AS carry_p10,
    percentile_cont(0.9) WITHIN GROUP (ORDER BY m.carry_m)::float8  AS carry_p90,
    avg(m.lateral_m)::float8                                        AS lateral_avg,
    coalesce(stddev_samp(m.lateral_m), 0)::float8                   AS lateral_stddev,
    avg(s.ball_speed_mps)::float8                                   AS ball_speed_avg,
    count(m.smash_factor)::integer                                  AS smash_shots,
    coalesce(avg(m.smash_factor), 0)::float8                        AS smash_avg
FROM shots s
JOIN shot_metrics m ON m.shot_id = s.id
WHERE s.athlete_id = @athlete_id
  AND (s.session_id = @session_id) = @in_session::boolean
  AND (coalesce(cardinality(@clubs::text[]), 0) = 0 OR s.club = ANY(@clubs::text[]))
GROUP BY s.club
ORDER BY carry_avg DESC;

-- name: GetSessionSummary :one
SELECT * FROM session_summaries WHERE session_id = $1;

-- name: SaveSessionCoaching :exec
-- Written once per session, in the same transaction as the dedupe row.
INSERT INTO session_summaries (
    session_id, shot_count, status, coaching, coach_model, prompt_version,
    input_tokens, output_tokens, cost_usd, latency_ms
) VALUES (
    @session_id, @shot_count, @status, @coaching, @coach_model, @prompt_version,
    @input_tokens, @output_tokens, @cost_usd, @latency_ms
)
ON CONFLICT (session_id) DO UPDATE SET
    status         = excluded.status,
    coaching       = excluded.coaching,
    coach_model    = excluded.coach_model,
    prompt_version = excluded.prompt_version,
    input_tokens   = excluded.input_tokens,
    output_tokens  = excluded.output_tokens,
    cost_usd       = excluded.cost_usd,
    latency_ms     = excluded.latency_ms,
    updated_at     = now();
