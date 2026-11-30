
CREATE EXTENSION IF NOT EXISTS btree_gist;

CREATE TABLE persons_copy (
    id uuid PRIMARY KEY,
    version bigint NOT NULL
);

CREATE TABLE departments_copy (
    id uuid PRIMARY KEY,
    version bigint NOT NULL,
    data jsonb NOT NULL
);

CREATE TABLE employments_copy (
    id uuid PRIMARY KEY,
    person_id uuid NOT NULL,
    version bigint NOT NULL,
    data jsonb NOT NULL
);
CREATE INDEX employments_copy_person ON employments_copy (person_id);

CREATE TABLE attendance_events_copy (
    id uuid NOT NULL,
    person_id uuid NOT NULL,
    at timestamptz NOT NULL,
    kind text NOT NULL,
    uncertain boolean NOT NULL,
    remote boolean NOT NULL,
    version bigint NOT NULL,
    PRIMARY KEY (id, at)
) PARTITION BY RANGE (at);
CREATE INDEX attendance_events_copy_person_at ON attendance_events_copy (person_id, at);

CREATE TABLE plans_copy (
    employment_id uuid NOT NULL,
    month date NOT NULL CHECK (extract(day FROM month) = 1),
    person_id uuid NOT NULL,
    days jsonb NOT NULL,
    version bigint NOT NULL,
    PRIMARY KEY (employment_id, month)
);
CREATE INDEX plans_copy_person_month ON plans_copy (person_id, month);

CREATE TABLE absences_copy (
    id uuid PRIMARY KEY,
    employment_id uuid NOT NULL,
    person_id uuid NOT NULL,
    dates daterange NOT NULL,
    data jsonb NOT NULL,
    version bigint NOT NULL
);
CREATE INDEX absences_copy_person ON absences_copy (person_id);

CREATE TABLE holidays_copy (
    date date PRIMARY KEY,
    version bigint NOT NULL
);

CREATE TABLE policies (
    id uuid PRIMARY KEY,
    name text NOT NULL,
    status text NOT NULL CHECK (status IN ('active', 'archived'))
);

CREATE TABLE policy_versions (
    policy_id uuid NOT NULL REFERENCES policies,
    valid_from date NOT NULL,
    content jsonb NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (policy_id, valid_from)
);

CREATE TABLE policy_assignments (
    id uuid PRIMARY KEY,
    target_kind text NOT NULL CHECK (target_kind IN ('department', 'employment')),
    target_id uuid NOT NULL,
    policy_id uuid REFERENCES policies,
    during daterange NOT NULL,
    EXCLUDE USING gist (target_kind WITH =, target_id WITH =, during WITH &&)
);
