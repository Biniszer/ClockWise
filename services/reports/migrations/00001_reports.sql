-- +goose Up
CREATE TABLE templates (
    id uuid PRIMARY KEY,
    owner_id uuid NOT NULL,
    name text NOT NULL,
    shared boolean NOT NULL,
    definition jsonb NOT NULL,
    version bigint NOT NULL DEFAULT 1
);
CREATE INDEX templates_owner ON templates (owner_id);

CREATE TABLE report_jobs (
    id uuid PRIMARY KEY,
    ordered_by uuid NOT NULL,
    template_id uuid,
    template_name text NOT NULL,
    definition jsonb NOT NULL,
    from_date date NOT NULL,
    to_date date NOT NULL,
    preview boolean NOT NULL,
    state text NOT NULL DEFAULT 'queued' CHECK (state IN ('queued', 'running', 'done', 'failed')),
    item_count bigint NOT NULL,
    result_path text,
    table_path text,
    row_count bigint,
    pages bigint[],
    error text,
    ordered_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL
);
CREATE INDEX report_jobs_ordered_by ON report_jobs (ordered_by, ordered_at DESC, id DESC);
CREATE INDEX report_jobs_expires ON report_jobs (expires_at);

CREATE TABLE persons_copy (
    id uuid PRIMARY KEY,
    first_name text NOT NULL,
    last_name text NOT NULL,
    employee_number text,
    version bigint NOT NULL
);
CREATE TABLE identities_copy (person_id uuid PRIMARY KEY, subjects text[] NOT NULL, version bigint NOT NULL);
CREATE INDEX identities_copy_subjects ON identities_copy USING gin (subjects);
CREATE TABLE departments_copy (
    id uuid PRIMARY KEY,
    name text NOT NULL,
    parent jsonb NOT NULL,
    version bigint NOT NULL
);
CREATE TABLE employments_copy (
    id uuid PRIMARY KEY,
    person_id uuid NOT NULL,
    start_date date NOT NULL,
    end_date date,
    department jsonb NOT NULL,
    fte jsonb NOT NULL,
    version bigint NOT NULL
);
CREATE INDEX employments_copy_person ON employments_copy (person_id);
CREATE TABLE roles_copy (id uuid PRIMARY KEY, permissions text[] NOT NULL, version bigint NOT NULL);
CREATE TABLE role_assignments_copy (
    id uuid PRIMARY KEY,
    employment_id uuid NOT NULL,
    role_id uuid NOT NULL,
    scope jsonb NOT NULL,
    version bigint NOT NULL
);
CREATE INDEX role_assignments_copy_employment ON role_assignments_copy (employment_id);
CREATE TABLE absences_copy (
    id uuid PRIMARY KEY,
    employment_id uuid NOT NULL,
    behaviour text NOT NULL,
    from_date date NOT NULL,
    to_date date NOT NULL,
    version bigint NOT NULL
);
CREATE INDEX absences_copy_employment ON absences_copy (employment_id, from_date);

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
DROP TABLE rebuild_keys, consumer_rebuilds, consumer_offsets, outbox, absences_copy, role_assignments_copy, roles_copy,
    employments_copy, departments_copy, identities_copy, persons_copy, report_jobs, templates;
