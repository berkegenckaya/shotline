-- +goose Up
-- All physical quantities are stored in SI units (m/s, m, deg, rpm);
-- conversion to mph/yards is a presentation concern.

CREATE TABLE athletes (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name        text NOT NULL,
    handedness  text NOT NULL DEFAULT 'right' CHECK (handedness IN ('right', 'left')),
    created_at  timestamptz NOT NULL DEFAULT now()
);

-- A device authenticates with an API key; only a SHA-256 hash is stored,
-- so a database leak does not leak usable credentials.
CREATE TABLE devices (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    athlete_id    uuid NOT NULL REFERENCES athletes (id),
    name          text NOT NULL,
    api_key_hash  bytea NOT NULL UNIQUE,
    created_at    timestamptz NOT NULL DEFAULT now(),
    revoked_at    timestamptz
);

CREATE TABLE sessions (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    athlete_id  uuid NOT NULL REFERENCES athletes (id),
    device_id   uuid NOT NULL REFERENCES devices (id),
    status      text NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'closed')),
    started_at  timestamptz NOT NULL DEFAULT now(),
    closed_at   timestamptz
);
CREATE INDEX sessions_athlete_started_idx ON sessions (athlete_id, started_at DESC);

-- Raw measurements exactly as the launch monitor reported them.
CREATE TABLE shots (
    id                    uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    session_id            uuid NOT NULL REFERENCES sessions (id),
    athlete_id            uuid NOT NULL REFERENCES athletes (id),
    seq                   integer NOT NULL CHECK (seq > 0),
    club                  text NOT NULL,
    ball_speed_mps        double precision NOT NULL,
    club_speed_mps        double precision,
    launch_angle_deg      double precision NOT NULL,
    launch_direction_deg  double precision NOT NULL DEFAULT 0,
    spin_rpm              double precision NOT NULL,
    spin_axis_deg         double precision NOT NULL DEFAULT 0,
    captured_at           timestamptz NOT NULL,
    created_at            timestamptz NOT NULL DEFAULT now(),
    -- the device numbers shots; a replayed shot cannot create a second row
    UNIQUE (session_id, seq)
);
CREATE INDEX shots_athlete_club_idx ON shots (athlete_id, club, captured_at DESC);

-- Values derived by the processor's flight model.
CREATE TABLE shot_metrics (
    shot_id        uuid PRIMARY KEY REFERENCES shots (id),
    carry_m        double precision NOT NULL,
    total_m        double precision NOT NULL,
    apex_m         double precision NOT NULL,
    lateral_m      double precision NOT NULL,
    flight_time_s  double precision NOT NULL,
    smash_factor   double precision,
    model_version  text NOT NULL,
    computed_at    timestamptz NOT NULL DEFAULT now()
);

-- One row per session, maintained by the processor.
CREATE TABLE session_summaries (
    session_id      uuid PRIMARY KEY REFERENCES sessions (id),
    shot_count      integer NOT NULL DEFAULT 0,
    coaching        jsonb,
    coach_model     text,
    prompt_version  text,
    updated_at      timestamptz NOT NULL DEFAULT now()
);

-- Transactional outbox: events are written in the same transaction as the
-- data they describe, then published to Pub/Sub by the relay.
CREATE TABLE outbox (
    id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    topic         text NOT NULL,
    ordering_key  text NOT NULL DEFAULT '',
    payload       jsonb NOT NULL,
    attributes    jsonb NOT NULL DEFAULT '{}',
    created_at    timestamptz NOT NULL DEFAULT now(),
    published_at  timestamptz,
    attempts      integer NOT NULL DEFAULT 0,
    last_error    text
);
-- The relay only ever scans unpublished rows; a partial index keeps that
-- scan tiny no matter how large the table grows.
CREATE INDEX outbox_unpublished_idx ON outbox (id) WHERE published_at IS NULL;

-- HTTP idempotency: a retried request with the same key gets the stored
-- response instead of being executed twice.
CREATE TABLE idempotency_keys (
    device_id        uuid NOT NULL REFERENCES devices (id),
    key              text NOT NULL,
    request_hash     bytea NOT NULL,
    response_status  integer NOT NULL,
    response_body    jsonb NOT NULL,
    created_at       timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (device_id, key)
);

-- Consumer-side deduplication: Pub/Sub delivers at least once.
CREATE TABLE processed_messages (
    consumer      text NOT NULL,
    message_id    text NOT NULL,
    processed_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (consumer, message_id)
);

-- +goose Down
DROP TABLE processed_messages;
DROP TABLE idempotency_keys;
DROP TABLE outbox;
DROP TABLE session_summaries;
DROP TABLE shot_metrics;
DROP TABLE shots;
DROP TABLE sessions;
DROP TABLE devices;
DROP TABLE athletes;
