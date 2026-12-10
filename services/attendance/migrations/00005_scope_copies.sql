-- +goose Up
CREATE TABLE persons_copy (id uuid PRIMARY KEY, first_name text NOT NULL, last_name text NOT NULL, version bigint NOT NULL);
CREATE TABLE departments_copy (id uuid PRIMARY KEY, parent jsonb NOT NULL, version bigint NOT NULL);
CREATE TABLE employments_copy (
    id uuid PRIMARY KEY,
    person_id uuid NOT NULL,
    start_date date NOT NULL,
    end_date date,
    department jsonb NOT NULL,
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
CREATE INDEX attendance_events_multi_device ON attendance_events (at, id) WHERE 'multi_device' = ANY (flags);

-- +goose Down
DROP INDEX attendance_events_multi_device;
DROP TABLE role_assignments_copy, roles_copy, employments_copy, departments_copy, persons_copy;
