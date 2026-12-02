-- +goose Up
-- jsonb normalizes key order and whitespace, so a replayed response was
-- equivalent but not byte-identical to the original. Store the exact bytes.
ALTER TABLE idempotency_keys
    ALTER COLUMN response_body TYPE bytea USING convert_to(response_body::text, 'UTF8');

-- +goose Down
ALTER TABLE idempotency_keys
    ALTER COLUMN response_body TYPE jsonb USING convert_from(response_body, 'UTF8')::jsonb;
