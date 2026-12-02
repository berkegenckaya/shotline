-- name: InsertOutbox :exec
INSERT INTO outbox (topic, ordering_key, payload, attributes)
VALUES ($1, $2, $3, $4);
