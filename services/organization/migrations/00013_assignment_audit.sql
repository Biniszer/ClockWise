-- +goose Up
CREATE TABLE assignment_audit (
    id uuid PRIMARY KEY,
    at timestamptz NOT NULL DEFAULT now(),
    actor_person_id uuid,
    kind text NOT NULL CHECK (kind IN ('assignment', 'role')),
    target_id uuid NOT NULL,
    subject_person_id uuid,
    before jsonb,
    after jsonb
);
CREATE INDEX assignment_audit_subject ON assignment_audit (subject_person_id, id);

-- +goose Down
DROP TABLE assignment_audit;
