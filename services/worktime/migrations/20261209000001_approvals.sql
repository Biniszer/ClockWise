CREATE TABLE settlement_approvals (
    id uuid PRIMARY KEY,
    employment_id uuid NOT NULL,
    person_id uuid NOT NULL,
    period_start date NOT NULL,
    period_end date NOT NULL,
    author uuid NOT NULL,
    at timestamptz NOT NULL DEFAULT now(),
    measures bytea NOT NULL,
    to_hr boolean NOT NULL,
    comment text,
    state text NOT NULL CHECK (state IN ('active', 'expired')),
    expired_at timestamptz,
    diff jsonb,
    CHECK (NOT to_hr OR comment IS NOT NULL)
);
CREATE INDEX settlement_approvals_period ON settlement_approvals (employment_id, period_start, at);
CREATE UNIQUE INDEX settlement_approvals_active ON settlement_approvals (employment_id, period_start) WHERE state = 'active';
CREATE INDEX settlement_approvals_person ON settlement_approvals (person_id);

CREATE TABLE verification_requests (
    id uuid PRIMARY KEY,
    employment_id uuid NOT NULL,
    person_id uuid NOT NULL,
    period_start date NOT NULL,
    author uuid NOT NULL,
    at timestamptz NOT NULL DEFAULT now(),
    comment text NOT NULL,
    resolved_at timestamptz
);
CREATE INDEX verification_requests_period ON verification_requests (employment_id, period_start);
CREATE INDEX verification_requests_person ON verification_requests (person_id);
