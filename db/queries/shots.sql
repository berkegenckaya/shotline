-- name: InsertShot :one
INSERT INTO shots (
    session_id, athlete_id, seq, club,
    ball_speed_mps, club_speed_mps, launch_angle_deg, launch_direction_deg,
    spin_rpm, spin_axis_deg, captured_at
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11
)
RETURNING *;

-- name: CountShotsInSession :one
SELECT count(*) FROM shots WHERE session_id = $1;
