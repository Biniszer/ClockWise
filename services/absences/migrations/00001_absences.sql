-- +goose Up
CREATE TABLE absence_types (
    id uuid PRIMARY KEY,
    name text NOT NULL,
    behaviour text NOT NULL CHECK (behaviour IN ('annual_leave', 'paid_absence', 'sick', 'unpaid_absence', 'unexcused',
        'time_off_overtime_1_1', 'time_off_overtime_1_5', 'day_off_compensation', 'work_equivalent')),
    employee_request boolean NOT NULL,
    active boolean NOT NULL DEFAULT true,
    limit_kind text NOT NULL CHECK (limit_kind IN ('pool', 'annual', 'per_event', 'none')),
    limit_params jsonb NOT NULL DEFAULT '{}',
    CHECK (limit_kind <> 'pool' OR behaviour = 'annual_leave')
);

CREATE TABLE absences (
    id uuid PRIMARY KEY,
    employment_id uuid NOT NULL,
    person_id uuid NOT NULL,
    type_id uuid NOT NULL REFERENCES absence_types,
    from_date date NOT NULL,
    to_date date NOT NULL CHECK (to_date >= from_date),
    start_time text,
    end_time text,
    for_date date,
    unit text CHECK (unit IN ('days', 'hours')),
    note text,
    state text NOT NULL CHECK (state IN ('submitted', 'approved', 'rejected', 'withdrawn', 'cancelled')),
    cancellation text CHECK (cancellation IN ('requested', 'rejected')),
    reason text,
    submitted_by uuid NOT NULL,
    decided_by uuid,
    submitted_at timestamptz NOT NULL,
    decided_at timestamptz,
    version bigint NOT NULL,
    changed_at timestamptz NOT NULL DEFAULT now(),
    CHECK ((start_time IS NULL) = (end_time IS NULL)),
    CHECK (start_time IS NULL OR from_date = to_date)
);
CREATE INDEX absences_employment_dates ON absences (employment_id, from_date, to_date);
CREATE INDEX absences_person ON absences (person_id);
CREATE INDEX absences_pending ON absences (submitted_at) WHERE state = 'submitted' OR cancellation = 'requested';
CREATE INDEX absences_changed_at ON absences (changed_at, id);

CREATE TABLE leave_entitlements (
    employment_id uuid NOT NULL,
    year integer NOT NULL,
    days integer NOT NULL CHECK (days >= 0),
    PRIMARY KEY (employment_id, year)
);

CREATE TABLE absence_audit (
    id uuid PRIMARY KEY,
    absence_id uuid NOT NULL,
    actor_person_id uuid NOT NULL,
    at timestamptz NOT NULL,
    action text NOT NULL,
    reason text,
    warnings jsonb NOT NULL DEFAULT '[]'
);
CREATE INDEX absence_audit_absence ON absence_audit (absence_id);

-- +goose StatementBegin
CREATE FUNCTION set_changed_at() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.changed_at := now();
    RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER absences_changed_at BEFORE INSERT OR UPDATE ON absences FOR EACH ROW EXECUTE FUNCTION set_changed_at();

INSERT INTO absence_types (id, name, behaviour, employee_request, limit_kind, limit_params) VALUES
    ('a65e0000-0000-4000-8000-000000000001', 'Urlop wypoczynkowy', 'annual_leave', true, 'pool', '{}'),
    ('a65e0000-0000-4000-8000-000000000002', 'Urlop na żądanie', 'annual_leave', true, 'pool', '{"onDemandDays": 4}'),
    ('a65e0000-0000-4000-8000-000000000003', 'Opieka nad dzieckiem (art. 188)', 'paid_absence', true, 'annual', '{"unit": "days_or_hours", "days": 2, "hours": 16}'),
    ('a65e0000-0000-4000-8000-000000000004', 'Siła wyższa (art. 148¹)', 'paid_absence', true, 'annual', '{"unit": "days_or_hours", "days": 2, "hours": 16}'),
    ('a65e0000-0000-4000-8000-000000000005', 'Urlop opiekuńczy (art. 173¹)', 'unpaid_absence', true, 'annual', '{"unit": "days", "days": 5}'),
    ('a65e0000-0000-4000-8000-000000000006', 'Okolicznościowy 2 dni', 'paid_absence', true, 'per_event', '{"maxDays": 2}'),
    ('a65e0000-0000-4000-8000-000000000007', 'Okolicznościowy 1 dzień', 'paid_absence', true, 'per_event', '{"maxDays": 1}'),
    ('a65e0000-0000-4000-8000-000000000008', 'Honorowe krwiodawstwo', 'paid_absence', true, 'per_event', '{"maxDays": 2}'),
    ('a65e0000-0000-4000-8000-000000000009', 'Szukanie pracy (art. 37)', 'paid_absence', true, 'per_event', '{"maxDays": 3}'),
    ('a65e0000-0000-4000-8000-00000000000a', 'Urlop szkoleniowy (art. 103²)', 'paid_absence', true, 'per_event', '{"maxDays": 21}'),
    ('a65e0000-0000-4000-8000-00000000000b', 'Delegacja', 'work_equivalent', true, 'none', '{}'),
    ('a65e0000-0000-4000-8000-00000000000c', 'Szkolenie', 'work_equivalent', true, 'none', '{}'),
    ('a65e0000-0000-4000-8000-00000000000d', 'Badania okresowe', 'paid_absence', false, 'none', '{}'),
    ('a65e0000-0000-4000-8000-00000000000e', 'Zwolnienie przez pracodawcę', 'paid_absence', false, 'none', '{}'),
    ('a65e0000-0000-4000-8000-00000000000f', 'Zwolnienie lekarskie (L4)', 'sick', false, 'none', '{}'),
    ('a65e0000-0000-4000-8000-000000000010', 'Urlop bezpłatny', 'unpaid_absence', true, 'none', '{}'),
    ('a65e0000-0000-4000-8000-000000000011', 'Urlop macierzyński', 'paid_absence', false, 'none', '{}'),
    ('a65e0000-0000-4000-8000-000000000012', 'Urlop rodzicielski', 'paid_absence', false, 'none', '{}'),
    ('a65e0000-0000-4000-8000-000000000013', 'Odbiór nadgodzin 1:1', 'time_off_overtime_1_1', true, 'none', '{}'),
    ('a65e0000-0000-4000-8000-000000000014', 'Odbiór nadgodzin 1:1,5', 'time_off_overtime_1_5', true, 'none', '{}'),
    ('a65e0000-0000-4000-8000-000000000015', 'Odbiór dnia wolnego', 'day_off_compensation', true, 'none', '{}')
ON CONFLICT (id) DO NOTHING;

CREATE TABLE persons_copy (id uuid PRIMARY KEY, first_name text NOT NULL, last_name text NOT NULL, version bigint NOT NULL);
CREATE TABLE identities_copy (person_id uuid PRIMARY KEY, subjects text[] NOT NULL, version bigint NOT NULL);
CREATE INDEX identities_copy_subjects ON identities_copy USING gin (subjects);
CREATE TABLE departments_copy (
    id uuid PRIMARY KEY,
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
    fte jsonb NOT NULL,
    norm jsonb NOT NULL,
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
CREATE TABLE holidays_copy (year integer PRIMARY KEY, dates date[] NOT NULL, version bigint NOT NULL);
CREATE TABLE plans_copy (
    employment_id uuid NOT NULL,
    month date NOT NULL,
    person_id uuid NOT NULL,
    minutes jsonb NOT NULL,
    version bigint NOT NULL,
    PRIMARY KEY (employment_id, month)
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
DROP TABLE rebuild_keys, consumer_rebuilds, consumer_offsets, outbox, plans_copy, holidays_copy, role_assignments_copy,
    roles_copy, employments_copy, departments_copy, identities_copy, persons_copy, absence_audit, leave_entitlements,
    absences, absence_types;
DROP FUNCTION set_changed_at();
