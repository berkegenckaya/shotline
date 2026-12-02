-- name: GetSessionForAthlete :one
-- Scoped to the caller's athlete: another athlete's session looks the same
-- as a missing one, so ids cannot be probed.
SELECT * FROM sessions WHERE id = $1 AND athlete_id = $2;

-- name: ListSessionShots :many
-- Keyset (cursor) pagination: "after seq N" instead of OFFSET, so a page
-- costs the same no matter how deep it is and shots arriving meanwhile
-- cannot shift rows between pages. Served by the (session_id, seq) unique index.
-- Metrics are NULL until the processor has handled the shot.
SELECT
    s.id, s.seq, s.club,
    s.ball_speed_mps, s.club_speed_mps, s.launch_angle_deg, s.launch_direction_deg,
    s.spin_rpm, s.spin_axis_deg, s.captured_at,
    m.carry_m, m.total_m, m.apex_m, m.lateral_m, m.flight_time_s, m.smash_factor
FROM shots s
LEFT JOIN shot_metrics m ON m.shot_id = s.id
WHERE s.session_id = @session_id AND s.seq > @after_seq
ORDER BY s.seq
LIMIT @page_size;

-- name: GetSessionShot :one
-- One shot with its metrics, for pushing to live views once processed.
SELECT
    s.id, s.seq, s.club,
    s.ball_speed_mps, s.club_speed_mps, s.launch_angle_deg, s.launch_direction_deg,
    s.spin_rpm, s.spin_axis_deg, s.captured_at,
    m.carry_m, m.total_m, m.apex_m, m.lateral_m, m.flight_time_s, m.smash_factor
FROM shots s
LEFT JOIN shot_metrics m ON m.shot_id = s.id
WHERE s.id = @shot_id AND s.session_id = @session_id;

-- name: AthleteClubStats :many
-- Per-club aggregates over processed shots (unprocessed ones have no
-- metrics yet). Percentiles show the spread a plain average hides: a few
-- topped shots drag the mean down while the median barely moves.
-- lateral_stddev is the dispersion number coaches look at. It is undefined
-- for a single shot, and smash_avg when no club speed was measured
-- (smash_shots = 0): both come back as 0 here because sqlc cannot infer that
-- an aggregate is nullable, and the service turns them into nulls.
-- Optional filters narrow it to one club, one session, or shots captured
-- in [since, before). Longest clubs first, the order clubs sit in a bag.
SELECT
    s.club,
    count(*)::integer                                              AS shots,
    avg(m.carry_m)::float8                                         AS carry_avg,
    percentile_cont(0.1) WITHIN GROUP (ORDER BY m.carry_m)::float8 AS carry_p10,
    percentile_cont(0.5) WITHIN GROUP (ORDER BY m.carry_m)::float8 AS carry_p50,
    percentile_cont(0.9) WITHIN GROUP (ORDER BY m.carry_m)::float8 AS carry_p90,
    max(m.carry_m)::float8                                         AS carry_best,
    avg(m.total_m)::float8                                         AS total_avg,
    avg(m.apex_m)::float8                                          AS apex_avg,
    avg(m.lateral_m)::float8                                       AS lateral_avg,
    coalesce(stddev_samp(m.lateral_m), 0)::float8                  AS lateral_stddev,
    avg(s.ball_speed_mps)::float8                                  AS ball_speed_avg,
    max(s.ball_speed_mps)::float8                                  AS ball_speed_best,
    count(m.smash_factor)::integer                                 AS smash_shots,
    coalesce(avg(m.smash_factor), 0)::float8                       AS smash_avg
FROM shots s
JOIN shot_metrics m ON m.shot_id = s.id
WHERE s.athlete_id = @athlete_id
  AND (sqlc.narg(club)::text IS NULL OR s.club = sqlc.narg(club))
  AND (sqlc.narg(session_id)::uuid IS NULL OR s.session_id = sqlc.narg(session_id))
  AND (sqlc.narg(since)::timestamptz IS NULL OR s.captured_at >= sqlc.narg(since))
  AND (sqlc.narg(before)::timestamptz IS NULL OR s.captured_at < sqlc.narg(before))
GROUP BY s.club
ORDER BY carry_avg DESC;
