-- +goose Up
ALTER TABLE accounts ADD COLUMN email text, ADD COLUMN code_expires_at timestamptz;
UPDATE accounts a SET email = p.email FROM persons p WHERE p.id = a.person_id AND p.email ~ '^[^\s@<>"]+@[^\s@<>"]+$';

CREATE OR REPLACE VIEW person_accounts AS
SELECT p.id, p.first_name, p.last_name, p.email, p.employee_number, p.version, p.created_at,
    a.login, coalesce(a.state, 'none')::text AS account_state, a.error AS account_error, a.email AS account_email
FROM persons p LEFT JOIN accounts a ON a.person_id = p.id
WHERE NOT EXISTS (SELECT 1 FROM person_deletions d WHERE d.person_id = p.id);

CREATE TABLE access_mails (
    id uuid PRIMARY KEY,
    person_id uuid NOT NULL,
    address text NOT NULL,
    subject text NOT NULL,
    body text NOT NULL,
    created_at timestamptz NOT NULL,
    attempts int NOT NULL DEFAULT 0,
    next_attempt_at timestamptz NOT NULL,
    last_error text,
    failed_at timestamptz
);
CREATE INDEX access_mails_due ON access_mails (next_attempt_at) WHERE failed_at IS NULL;

ALTER TABLE assignment_audit DROP CONSTRAINT assignment_audit_kind_check;
ALTER TABLE assignment_audit ADD CONSTRAINT assignment_audit_kind_check
    CHECK (kind IN ('assignment', 'role', 'account', 'activation_code', 'login_reset', 'pairing_code', 'request', 'mail'));

-- +goose Down
DELETE FROM assignment_audit WHERE kind = 'mail';
ALTER TABLE assignment_audit DROP CONSTRAINT assignment_audit_kind_check;
ALTER TABLE assignment_audit ADD CONSTRAINT assignment_audit_kind_check
    CHECK (kind IN ('assignment', 'role', 'account', 'activation_code', 'login_reset', 'pairing_code', 'request'));
DROP TABLE access_mails;
DROP VIEW person_accounts;
CREATE VIEW person_accounts AS
SELECT p.id, p.first_name, p.last_name, p.email, p.employee_number, p.version, p.created_at,
    a.login, coalesce(a.state, 'none')::text AS account_state, a.error AS account_error
FROM persons p LEFT JOIN accounts a ON a.person_id = p.id
WHERE NOT EXISTS (SELECT 1 FROM person_deletions d WHERE d.person_id = p.id);
ALTER TABLE accounts DROP COLUMN email, DROP COLUMN code_expires_at;
