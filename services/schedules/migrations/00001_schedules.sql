-- +goose Up
CREATE TABLE plan_months (
    employment_id uuid NOT NULL,
    month date NOT NULL CHECK (extract(day FROM month) = 1),
    person_id uuid NOT NULL,
    published jsonb NOT NULL DEFAULT '{}',
    draft jsonb NOT NULL DEFAULT '{}',
    version bigint NOT NULL DEFAULT 0,
    changed_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (employment_id, month)
);
CREATE INDEX plan_months_person_month ON plan_months (person_id, month);
CREATE INDEX plan_months_changed_at ON plan_months (changed_at, employment_id, month);

CREATE TABLE plan_audit (
    id uuid PRIMARY KEY,
    employment_id uuid NOT NULL,
    date date NOT NULL,
    actor_person_id uuid NOT NULL,
    at timestamptz NOT NULL,
    kind text NOT NULL CHECK (kind IN ('publish', 'publish_past')),
    before jsonb,
    after jsonb NOT NULL,
    warnings jsonb NOT NULL DEFAULT '[]'
);
CREATE INDEX plan_audit_employment_date ON plan_audit (employment_id, date);

-- +goose StatementBegin
CREATE FUNCTION set_changed_at() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.changed_at := now();
    RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER plan_months_changed_at BEFORE INSERT OR UPDATE ON plan_months
    FOR EACH ROW EXECUTE FUNCTION set_changed_at();

CREATE TABLE persons_copy (
    id uuid PRIMARY KEY,
    first_name text NOT NULL,
    last_name text NOT NULL,
    version bigint NOT NULL
);
CREATE TABLE identities_copy (
    person_id uuid PRIMARY KEY,
    subjects text[] NOT NULL,
    version bigint NOT NULL
);
CREATE INDEX identities_copy_subjects ON identities_copy USING gin (subjects);
CREATE TABLE departments_copy (
    id uuid PRIMARY KEY,
    name text NOT NULL,
    start_date date NOT NULL,
    parent jsonb NOT NULL,
    time_zone jsonb NOT NULL,
    version bigint NOT NULL
);
CREATE TABLE employments_copy (
    id uuid PRIMARY KEY,
    person_id uuid NOT NULL,
    start_date date NOT NULL,
    end_date date,
    department jsonb NOT NULL,
    version bigint NOT NULL
);
CREATE INDEX employments_copy_person ON employments_copy (person_id);
CREATE TABLE roles_copy (
    id uuid PRIMARY KEY,
    permissions text[] NOT NULL,
    version bigint NOT NULL
);
CREATE TABLE role_assignments_copy (
    id uuid PRIMARY KEY,
    employment_id uuid NOT NULL,
    role_id uuid NOT NULL,
    scope jsonb NOT NULL,
    version bigint NOT NULL
);
CREATE INDEX role_assignments_copy_employment ON role_assignments_copy (employment_id);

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
    saved_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (topic, partition)
);
CREATE TABLE consumer_rebuilds (
    topic text NOT NULL,
    partition integer NOT NULL,
    target bigint NOT NULL,
    PRIMARY KEY (topic, partition)
);
CREATE UNLOGGED TABLE rebuild_keys (
    topic text NOT NULL,
    key bytea NOT NULL,
    PRIMARY KEY (topic, key)
);

-- +goose Down
DROP TABLE rebuild_keys, consumer_rebuilds, consumer_offsets, outbox, role_assignments_copy, roles_copy,
    employments_copy, departments_copy, identities_copy, persons_copy, plan_audit, plan_months;
DROP FUNCTION set_changed_at();
