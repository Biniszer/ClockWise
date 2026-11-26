-- +goose Up
CREATE TABLE attendance_events (
    id uuid NOT NULL,
    person_id uuid NOT NULL,
    kind text NOT NULL CHECK (kind IN ('in', 'out', 'private_out', 'private_return', 'business_out',
                                       'business_return', 'break_start', 'break_end')),
    at timestamptz NOT NULL,
    device_time timestamptz,
    received_at timestamptz NOT NULL,
    source text NOT NULL CHECK (source IN ('kiosk', 'mobile', 'web')),
    remote boolean NOT NULL CHECK (NOT remote OR source <> 'kiosk'),
    device_id uuid CHECK ((source = 'kiosk') = (device_id IS NOT NULL)),
    badge_id uuid,
    key_id uuid,
    flags text[] NOT NULL DEFAULT '{}',
    version bigint NOT NULL,
    PRIMARY KEY (id, at)
) PARTITION BY RANGE (at);
CREATE INDEX attendance_events_person_at ON attendance_events (person_id, at);
CREATE INDEX attendance_events_badge_at ON attendance_events (badge_id, at) WHERE badge_id IS NOT NULL;

CREATE TABLE badges_copy (
    id uuid PRIMARY KEY,
    person_id uuid NOT NULL,
    revoked_from timestamptz,
    version bigint NOT NULL
);
CREATE INDEX badges_copy_person ON badges_copy (person_id);
CREATE TABLE badge_keys_copy (
    id uuid PRIMARY KEY,
    public_key bytea NOT NULL,
    status text NOT NULL,
    version bigint NOT NULL
);
CREATE TABLE devices_copy (
    id uuid PRIMARY KEY,
    status text NOT NULL,
    retiring_from timestamptz,
    version bigint NOT NULL
);
CREATE TABLE identities_copy (
    person_id uuid PRIMARY KEY,
    subjects text[] NOT NULL,
    version bigint NOT NULL
);
CREATE INDEX identities_copy_subjects ON identities_copy USING gin (subjects);

CREATE TABLE outbox (
    id bigserial PRIMARY KEY,
    topic text NOT NULL,
    key bytea NOT NULL,
    ce_id uuid NOT NULL,
    ce_type text NOT NULL,
    ce_source text NOT NULL,
    payload bytea,
    traceparent text,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE consumer_offsets (
    topic text NOT NULL,
    partition integer NOT NULL,
    next_offset bigint NOT NULL,
    PRIMARY KEY (topic, partition)
);

-- +goose Down
DROP TABLE consumer_offsets, outbox, identities_copy, devices_copy, badge_keys_copy, badges_copy, attendance_events;
