-- +goose Up
CREATE TABLE templates (
    id uuid PRIMARY KEY,
    name text NOT NULL,
    days jsonb NOT NULL,
    created_by uuid NOT NULL
);

CREATE TABLE availability (
    person_id uuid NOT NULL,
    date date NOT NULL,
    start_time text,
    end_time text,
    note text,
    PRIMARY KEY (person_id, date),
    CHECK ((start_time IS NULL) = (end_time IS NULL))
);

CREATE TABLE swaps (
    id uuid PRIMARY KEY,
    kind text NOT NULL CHECK (kind IN ('swap', 'give')),
    requester_employment uuid NOT NULL,
    requester_person uuid NOT NULL,
    requester_date date NOT NULL,
    partner_employment uuid NOT NULL,
    partner_person uuid NOT NULL,
    partner_date date,
    state text NOT NULL CHECK (state IN ('requested', 'accepted', 'rejected_by_partner', 'approved', 'rejected', 'withdrawn')),
    reason text,
    plans_version jsonb NOT NULL,
    created_at timestamptz NOT NULL,
    decided_at timestamptz,
    decided_by uuid,
    CHECK ((kind = 'swap') = (partner_date IS NOT NULL))
);
CREATE INDEX swaps_open ON swaps (created_at) WHERE state IN ('requested', 'accepted');

CREATE TABLE holidays_copy (year integer PRIMARY KEY, dates date[] NOT NULL, version bigint NOT NULL);

CREATE TABLE absences_copy (
    id uuid PRIMARY KEY,
    employment_id uuid NOT NULL,
    person_id uuid NOT NULL,
    type_id uuid NOT NULL,
    behaviour text NOT NULL,
    state text NOT NULL,
    from_date date NOT NULL,
    to_date date NOT NULL,
    starts_at timestamptz,
    ends_at timestamptz,
    version bigint NOT NULL
);
CREATE INDEX absences_copy_person_dates ON absences_copy (person_id, from_date, to_date);

ALTER TABLE plan_audit DROP CONSTRAINT plan_audit_kind_check,
    ADD CONSTRAINT plan_audit_kind_check CHECK (kind IN ('publish', 'publish_past', 'swap'));

CREATE TABLE period_norms_copy (
    employment_id uuid NOT NULL,
    from_date date NOT NULL,
    to_date date NOT NULL,
    person_id uuid NOT NULL,
    norm_minutes integer NOT NULL,
    version bigint NOT NULL,
    PRIMARY KEY (employment_id, from_date)
);

-- +goose Down
ALTER TABLE plan_audit DROP CONSTRAINT plan_audit_kind_check,
    ADD CONSTRAINT plan_audit_kind_check CHECK (kind IN ('publish', 'publish_past'));
DROP TABLE period_norms_copy, absences_copy, holidays_copy, swaps, availability, templates;
