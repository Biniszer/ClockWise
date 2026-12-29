-- +goose Up
CREATE TABLE accounts (
    person_id uuid PRIMARY KEY REFERENCES persons,
    login text UNIQUE,
    state text NOT NULL DEFAULT 'none'
        CHECK (state IN ('none', 'pending', 'invited', 'failed', 'active', 'blocked')),
    error text,
    identities_version bigint NOT NULL DEFAULT 0,
    changed_at timestamptz NOT NULL DEFAULT now()
);
INSERT INTO accounts (person_id, login, state, error, identities_version, changed_at)
SELECT id, login, account_state, account_error, identities_version, changed_at FROM persons p
WHERE login IS NOT NULL OR account_state <> 'none' OR identities_version > 0
   OR EXISTS (SELECT 1 FROM identities i WHERE i.person_id = p.id);
CREATE TRIGGER accounts_changed_at BEFORE INSERT OR UPDATE ON accounts FOR EACH ROW EXECUTE FUNCTION set_changed_at();
CREATE INDEX accounts_changed_at ON accounts (changed_at, person_id);
ALTER TABLE identities DROP CONSTRAINT identities_person_id_fkey;
ALTER TABLE identities ADD CONSTRAINT identities_person_id_fkey FOREIGN KEY (person_id) REFERENCES accounts;
ALTER TABLE persons DROP COLUMN login, DROP COLUMN account_state, DROP COLUMN account_error, DROP COLUMN identities_version;

ALTER TABLE role_assignments ADD COLUMN person_id uuid REFERENCES persons;
UPDATE role_assignments a SET person_id = e.person_id, version = a.version + 1 FROM employments e WHERE e.id = a.employment_id;
ALTER TABLE role_assignments ALTER COLUMN person_id SET NOT NULL;
CREATE INDEX role_assignments_person ON role_assignments (person_id);

CREATE TABLE person_deletions (
    person_id uuid PRIMARY KEY REFERENCES persons ON DELETE CASCADE,
    requested_at timestamptz NOT NULL DEFAULT now()
);

CREATE VIEW person_accounts AS
SELECT p.id, p.first_name, p.last_name, p.email, p.employee_number, p.version, p.created_at,
    a.login, coalesce(a.state, 'none')::text AS account_state, a.error AS account_error
FROM persons p LEFT JOIN accounts a ON a.person_id = p.id
WHERE NOT EXISTS (SELECT 1 FROM person_deletions d WHERE d.person_id = p.id);

CREATE SCHEMA access;
CREATE TABLE access.outbox (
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
INSERT INTO access.outbox (topic, key, ce_id, ce_type, ce_source, payload, traceparent, created_at)
SELECT topic, key, ce_id, ce_type, ce_source, payload, traceparent, created_at FROM public.outbox
WHERE topic IN ('organization.identities', 'organization.roles', 'organization.role-assignments', 'organization.devices')
ORDER BY id;
DELETE FROM public.outbox
WHERE topic IN ('organization.identities', 'organization.roles', 'organization.role-assignments', 'organization.devices');
ALTER TABLE public.outbox ADD CONSTRAINT outbox_topic_check
    CHECK (topic NOT IN ('organization.identities', 'organization.roles', 'organization.role-assignments', 'organization.devices'));

-- +goose Down
ALTER TABLE public.outbox DROP CONSTRAINT outbox_topic_check;
INSERT INTO public.outbox (topic, key, ce_id, ce_type, ce_source, payload, traceparent, created_at)
SELECT topic, key, ce_id, ce_type, ce_source, payload, traceparent, created_at FROM access.outbox ORDER BY id;
DROP SCHEMA access CASCADE;
DROP VIEW person_accounts;
DROP TABLE person_deletions;
ALTER TABLE role_assignments DROP COLUMN person_id;
ALTER TABLE persons ADD COLUMN login text UNIQUE, ADD COLUMN account_error text,
    ADD COLUMN identities_version bigint NOT NULL DEFAULT 0,
    ADD COLUMN account_state text NOT NULL DEFAULT 'none'
        CHECK (account_state IN ('none', 'pending', 'invited', 'failed', 'active', 'blocked'));
UPDATE persons p SET login = a.login, account_state = a.state, account_error = a.error, identities_version = a.identities_version
FROM accounts a WHERE a.person_id = p.id;
ALTER TABLE identities DROP CONSTRAINT identities_person_id_fkey;
ALTER TABLE identities ADD CONSTRAINT identities_person_id_fkey FOREIGN KEY (person_id) REFERENCES persons;
DROP TABLE accounts;
