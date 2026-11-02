-- +goose Up
CREATE TABLE badge_keys (
    id uuid PRIMARY KEY,
    public_key bytea NOT NULL CHECK (length(public_key) = 32),
    status text NOT NULL CHECK (status IN ('active', 'retired', 'revoked')),
    version bigint NOT NULL
);
CREATE UNIQUE INDEX badge_keys_one_active ON badge_keys ((true)) WHERE status = 'active';

CREATE TABLE badges (
    id uuid PRIMARY KEY,
    person_id uuid NOT NULL REFERENCES persons,
    carrier text NOT NULL CHECK (carrier IN ('plastic', 'phone')),
    key_id uuid NOT NULL REFERENCES badge_keys,
    issued_at timestamptz NOT NULL,
    revoked_from timestamptz,
    version bigint NOT NULL
);
CREATE UNIQUE INDEX badges_one_active ON badges (person_id, carrier) WHERE revoked_from IS NULL;
CREATE INDEX badges_person ON badges (person_id);

CREATE TABLE devices (
    id uuid PRIMARY KEY,
    name text NOT NULL,
    status text NOT NULL CHECK (status IN ('pending', 'active', 'retiring', 'blocked')),
    retiring_until timestamptz CHECK ((status = 'retiring') = (retiring_until IS NOT NULL)),
    version bigint NOT NULL
);
CREATE INDEX devices_retiring ON devices (retiring_until) WHERE status = 'retiring';

-- +goose Down
DROP TABLE devices, badges, badge_keys;
