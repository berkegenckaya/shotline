-- name: CreateSession :one
INSERT INTO sessions (athlete_id, device_id) VALUES ($1, $2)
RETURNING *;

-- name: LockSession :one
-- Row lock so a shot cannot be recorded while the same session is being closed.
SELECT * FROM sessions WHERE id = $1 AND device_id = $2
FOR UPDATE;

-- name: CloseSession :one
UPDATE sessions SET status = 'closed', closed_at = now()
WHERE id = $1
RETURNING *;
