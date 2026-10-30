-- Local copies of facts owned by other services (D-012, D-038): one table per topic, one row per event key,
-- filter columns + JSONB, `version` = aggregate version of the source (D-013). Filled from fixtures in stage 2,
-- by Kafka consumers from stage 3.

CREATE EXTENSION IF NOT EXISTS btree_gist;

CREATE TABLE persons_copy (
    id uuid PRIMARY KEY,
    version bigint NOT NULL
);

-- data: {"parent": Temporal<uuid|null>, "timeZone": Temporal<IANA name|null>} (D-021)
CREATE TABLE departments_copy (
    id uuid PRIMARY KEY,
    version bigint NOT NULL,
    data jsonb NOT NULL
);

-- data: {"department": Temporal<uuid>, "fte", "fullTimeNorm", "additionalHoursThreshold": Temporal<...>} (D-005)
CREATE TABLE employments_copy (
    id uuid PRIMARY KEY,
    person_id uuid NOT NULL,
    version bigint NOT NULL,
    data jsonb NOT NULL
);
CREATE INDEX employments_copy_person ON employments_copy (person_id);

CREATE TABLE attendance_events_copy (
    id uuid PRIMARY KEY,
    person_id uuid NOT NULL,
    at timestamptz NOT NULL,
    kind text NOT NULL,
    uncertain boolean NOT NULL,
    remote boolean NOT NULL,
    version bigint NOT NULL
);
CREATE INDEX attendance_events_copy_person_at ON attendance_events_copy (person_id, at);

-- Key of `schedules.plans`: employment × month (D-026); days: [DayPlan]
CREATE TABLE plans_copy (
    employment_id uuid NOT NULL,
    month date NOT NULL CHECK (extract(day FROM month) = 1),
    person_id uuid NOT NULL,
    days jsonb NOT NULL,
    version bigint NOT NULL,
    PRIMARY KEY (employment_id, month)
);
CREATE INDEX plans_copy_person_month ON plans_copy (person_id, month);

-- data: {"behaviour", "span"} (engine::Absence without id); dates: days the absence touches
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

-- Owned data: settlement policies (D-012: never deleted), versions, assignments (D-033).
CREATE TABLE policies (
    id uuid PRIMARY KEY,
    name text NOT NULL,
    status text NOT NULL CHECK (status IN ('active', 'archived'))
);

-- content: serde of engine::PolicyVersion (D-038)
CREATE TABLE policy_versions (
    policy_id uuid NOT NULL REFERENCES policies,
    valid_from date NOT NULL,
    content jsonb NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (policy_id, valid_from)
);

-- Employment override wins over the direct department, no inheritance (D-033); policy_id NULL ends an override.
CREATE TABLE policy_assignments (
    id uuid PRIMARY KEY,
    target_kind text NOT NULL CHECK (target_kind IN ('department', 'employment')),
    target_id uuid NOT NULL,
    policy_id uuid REFERENCES policies,
    during daterange NOT NULL,
    EXCLUDE USING gist (target_kind WITH =, target_id WITH =, during WITH &&)
);
