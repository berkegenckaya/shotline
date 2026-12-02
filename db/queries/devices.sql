-- name: CreateAthlete :one
INSERT INTO athletes (name, handedness) VALUES ($1, $2)
RETURNING *;

-- name: CreateDevice :one
INSERT INTO devices (athlete_id, name, api_key_hash) VALUES ($1, $2, $3)
RETURNING id, athlete_id, name, created_at;

-- name: GetActiveDeviceByKeyHash :one
SELECT id, athlete_id FROM devices
WHERE api_key_hash = $1 AND revoked_at IS NULL;
