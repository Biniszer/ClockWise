-- +goose Up
CREATE TABLE access_requests (
    id uuid PRIMARY KEY,
    operation text NOT NULL,
    status text NOT NULL DEFAULT 'awaiting_confirmation'
        CHECK (status IN ('awaiting_confirmation', 'awaiting_approval', 'done', 'failed', 'rejected', 'withdrawn', 'expired')),
    actor_person_id uuid NOT NULL,
    approver_person_id uuid,
    subject_person_id uuid,
    subject_excluded boolean NOT NULL,
    target_id uuid,
    before jsonb,
    after jsonb,
    method text NOT NULL,
    path text NOT NULL,
    if_match text,
    body bytea,
    created_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    settled_at timestamptz
);
CREATE INDEX access_requests_open ON access_requests (expires_at) WHERE settled_at IS NULL;
CREATE INDEX access_requests_subject ON access_requests (subject_person_id, id);

CREATE TABLE access_confirmations (
    nonce_hash bytea PRIMARY KEY,
    request_id uuid NOT NULL REFERENCES access_requests ON DELETE CASCADE,
    person_id uuid NOT NULL,
    created_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL
);
CREATE INDEX access_confirmations_request ON access_confirmations (request_id);

ALTER TABLE assignment_audit ADD COLUMN approver_person_id uuid;
ALTER TABLE assignment_audit DROP CONSTRAINT assignment_audit_kind_check;
ALTER TABLE assignment_audit ADD CONSTRAINT assignment_audit_kind_check
    CHECK (kind IN ('assignment', 'role', 'account', 'activation_code', 'login_reset', 'pairing_code', 'request'));

-- +goose Down
DELETE FROM assignment_audit WHERE kind NOT IN ('assignment', 'role');
ALTER TABLE assignment_audit DROP CONSTRAINT assignment_audit_kind_check;
ALTER TABLE assignment_audit ADD CONSTRAINT assignment_audit_kind_check CHECK (kind IN ('assignment', 'role'));
ALTER TABLE assignment_audit DROP COLUMN approver_person_id;
DROP TABLE access_confirmations, access_requests;
