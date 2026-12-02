-- name: AcquireIdempotencyLock :exec
-- Transaction-scoped advisory lock: concurrent requests with the same key
-- queue up here instead of both executing. Released on commit/rollback.
SELECT pg_advisory_xact_lock(hashtextextended(sqlc.arg(device_id)::text || ':' || sqlc.arg(key)::text, 0));

-- name: GetIdempotencyKey :one
SELECT request_hash, response_status, response_body FROM idempotency_keys
WHERE device_id = $1 AND key = $2;

-- name: SaveIdempotencyKey :exec
INSERT INTO idempotency_keys (device_id, key, request_hash, response_status, response_body)
VALUES ($1, $2, $3, $4, $5);
