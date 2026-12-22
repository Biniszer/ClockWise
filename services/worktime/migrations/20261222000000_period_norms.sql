CREATE TABLE period_norms (
    employment_id uuid NOT NULL,
    period_start date NOT NULL,
    period_end date NOT NULL,
    person_id uuid NOT NULL,
    minutes integer NOT NULL,
    version bigint NOT NULL,
    changed_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (employment_id, period_start)
);
CREATE INDEX period_norms_person ON period_norms (person_id);
CREATE INDEX period_norms_changed_at ON period_norms (changed_at, employment_id, period_start);
