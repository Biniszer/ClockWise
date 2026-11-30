CREATE TABLE corrections (
    id uuid NOT NULL,
    person_id uuid NOT NULL,
    op jsonb NOT NULL,
    reason text NOT NULL CHECK (reason <> ''),
    author_person_id uuid NOT NULL,
    request_id uuid,
    first_day date NOT NULL,
    last_day date NOT NULL,
    created_at timestamptz NOT NULL,
    PRIMARY KEY (id, first_day)
) PARTITION BY RANGE (first_day);
CREATE INDEX corrections_person_day ON corrections (person_id, first_day);

CREATE TABLE correction_requests (
    id uuid PRIMARY KEY,
    person_id uuid NOT NULL,
    op jsonb NOT NULL,
    reason text NOT NULL CHECK (reason <> ''),
    first_day date NOT NULL,
    last_day date NOT NULL,
    state text NOT NULL CHECK (state IN ('submitted', 'approved', 'rejected', 'withdrawn')),
    version bigint NOT NULL,
    decided_by uuid,
    decided_at timestamptz,
    correction_id uuid,
    created_at timestamptz NOT NULL
);
CREATE INDEX correction_requests_person ON correction_requests (person_id);
CREATE INDEX correction_requests_order ON correction_requests ((state <> 'submitted'), created_at DESC, id DESC);
