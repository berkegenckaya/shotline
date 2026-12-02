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
