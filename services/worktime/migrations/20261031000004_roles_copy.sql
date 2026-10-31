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
