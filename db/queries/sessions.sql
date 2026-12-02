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

-- name: ListAthleteSessions :many
-- An athlete's sessions, newest first, with how many shots each has and
-- which clubs were hit. Optionally limited to sessions started in
-- [since, before).
SELECT
    se.id, se.status, se.started_at, se.closed_at,
    count(sh.id)::integer                                    AS shots,
    coalesce(array_agg(DISTINCT sh.club ORDER BY sh.club)
             FILTER (WHERE sh.club IS NOT NULL), '{}')::text[] AS clubs
FROM sessions se
LEFT JOIN shots sh ON sh.session_id = se.id
WHERE se.athlete_id = @athlete_id
  AND (sqlc.narg(since)::timestamptz IS NULL OR se.started_at >= sqlc.narg(since))
  AND (sqlc.narg(before)::timestamptz IS NULL OR se.started_at < sqlc.narg(before))
GROUP BY se.id
ORDER BY se.started_at DESC
LIMIT @page_size;
