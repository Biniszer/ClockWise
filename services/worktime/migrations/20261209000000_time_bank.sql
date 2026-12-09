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

CREATE SEQUENCE dirty_persons_seq;
CREATE TABLE dirty_persons (
    person_id uuid PRIMARY KEY,
    seq bigint NOT NULL DEFAULT nextval('dirty_persons_seq')
);
CREATE INDEX dirty_persons_seq_idx ON dirty_persons (seq);

CREATE TABLE time_bank_periods (
    employment_id uuid NOT NULL,
    period_start date NOT NULL,
    period_end date NOT NULL,
    person_id uuid NOT NULL,
    balance bigint NOT NULL,
    carried bigint NOT NULL,
    PRIMARY KEY (employment_id, period_start)
);
CREATE INDEX time_bank_periods_end ON time_bank_periods (employment_id, period_end);
CREATE INDEX time_bank_periods_person ON time_bank_periods (person_id);

CREATE TABLE time_bank (
    employment_id uuid PRIMARY KEY,
    person_id uuid NOT NULL,
    balance bigint NOT NULL,
    as_of date NOT NULL,
    version bigint NOT NULL,
    changed_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX time_bank_person ON time_bank (person_id);
CREATE INDEX time_bank_changed_at ON time_bank (changed_at, employment_id);

INSERT INTO dirty_persons (person_id) SELECT id FROM persons_copy ON CONFLICT DO NOTHING;
