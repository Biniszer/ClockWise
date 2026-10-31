-- +goose Up
CREATE TABLE persons (
    id uuid PRIMARY KEY,
    first_name text NOT NULL,
    last_name text NOT NULL,
    email text,
    employee_number text UNIQUE,
    version bigint NOT NULL
);
CREATE INDEX persons_last_name ON persons (lower(last_name) text_pattern_ops, id);

CREATE TABLE departments (
    id uuid PRIMARY KEY,
    name text NOT NULL,
    start_date date NOT NULL,
    axes jsonb NOT NULL,
    version bigint NOT NULL
);

CREATE TABLE employments (
    id uuid PRIMARY KEY,
    person_id uuid NOT NULL REFERENCES persons,
    start_date date NOT NULL,
    end_date date CHECK (end_date >= start_date),
    axes jsonb NOT NULL,
    version bigint NOT NULL
);
CREATE INDEX employments_person ON employments (person_id);

CREATE TABLE roles (
    id uuid PRIMARY KEY,
    name text NOT NULL UNIQUE,
    permissions text[] NOT NULL,
    version bigint NOT NULL
);

CREATE TABLE role_assignments (
    id uuid PRIMARY KEY,
    employment_id uuid NOT NULL REFERENCES employments,
    role_id uuid NOT NULL REFERENCES roles,
    scope jsonb NOT NULL,
    version bigint NOT NULL
);
CREATE INDEX role_assignments_employment ON role_assignments (employment_id);
CREATE INDEX role_assignments_role ON role_assignments (role_id);

CREATE TABLE holidays (
    year integer PRIMARY KEY,
    days jsonb NOT NULL,
    version bigint NOT NULL
);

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

-- +goose Down
DROP TABLE outbox, holidays, role_assignments, roles, employments, departments, persons;
