-- name: InsertOutbox :exec
INSERT INTO outbox (topic, ordering_key, payload, attributes)
VALUES ($1, $2, $3, $4);

-- name: ClaimOutboxBatch :many
-- SKIP LOCKED lets several relay instances run at once: each claims a
-- different batch instead of blocking on (or double-publishing) the same rows.
SELECT id, topic, ordering_key, payload, attributes
FROM outbox
WHERE published_at IS NULL
ORDER BY id
LIMIT $1
FOR UPDATE SKIP LOCKED;

-- name: MarkOutboxPublished :exec
UPDATE outbox SET published_at = now(), attempts = attempts + 1, last_error = NULL
WHERE id = ANY(sqlc.arg(ids)::bigint[]);

-- name: MarkOutboxFailed :exec
UPDATE outbox SET attempts = attempts + 1, last_error = $2
WHERE id = $1;

-- name: DeletePublishedOutbox :execrows
DELETE FROM outbox
WHERE published_at IS NOT NULL AND published_at < sqlc.arg(before)::timestamptz;
