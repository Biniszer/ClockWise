ALTER TABLE dirty_persons ADD COLUMN sources text[] NOT NULL DEFAULT '{}';

CREATE TABLE closing_jobs (
    id uuid PRIMARY KEY,
    requested_by uuid NOT NULL,
    requested_at timestamptz NOT NULL DEFAULT now(),
    via_approval boolean NOT NULL,
    employments uuid[] NOT NULL,
    period_containing date NOT NULL,
    snapshot jsonb NOT NULL,
    state text NOT NULL CHECK (state IN ('pending', 'done')),
    result jsonb,
    done_at timestamptz
);
CREATE INDEX closing_jobs_pending ON closing_jobs (requested_at) WHERE state = 'pending';

CREATE TABLE closings (
    employment_id uuid NOT NULL,
    period_start date NOT NULL,
    period_end date NOT NULL,
    person_id uuid NOT NULL,
    state text NOT NULL CHECK (state IN ('closed', 'changed_after_close', 'reopened')),
    job_id uuid NOT NULL,
    closed_by uuid NOT NULL,
    closed_at timestamptz NOT NULL DEFAULT now(),
    policy_version text,
    result bytea NOT NULL,
    measures bytea NOT NULL,
    bank_opening bigint NOT NULL,
    bank_balance bigint NOT NULL,
    bank_payout bigint NOT NULL,
    version bigint NOT NULL,
    changed_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (employment_id, period_start)
);
CREATE INDEX closings_person ON closings (person_id);
CREATE INDEX closings_changed_at ON closings (changed_at, employment_id, period_start);

CREATE TABLE closing_diffs (
    id bigserial PRIMARY KEY,
    employment_id uuid NOT NULL,
    period_start date NOT NULL,
    closing_version bigint NOT NULL,
    detected_at timestamptz NOT NULL DEFAULT now(),
    measure text NOT NULL,
    before bigint NOT NULL,
    after bigint NOT NULL,
    sources text[] NOT NULL
);
CREATE INDEX closing_diffs_period ON closing_diffs (employment_id, period_start, closing_version);
