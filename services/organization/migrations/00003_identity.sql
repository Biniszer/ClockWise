-- +goose Up
ALTER TABLE persons ADD COLUMN account_state text NOT NULL DEFAULT 'none'
    CHECK (account_state IN ('none', 'pending', 'invited', 'failed'));
ALTER TABLE persons ADD COLUMN account_error text;
ALTER TABLE persons ADD COLUMN identities_version bigint NOT NULL DEFAULT 0;

CREATE TABLE identities (
    subject text PRIMARY KEY,
    person_id uuid NOT NULL REFERENCES persons
);
CREATE INDEX identities_person ON identities (person_id);

CREATE TABLE idp_jobs (
    id uuid PRIMARY KEY,
    person_id uuid NOT NULL REFERENCES persons,
    attempts integer NOT NULL DEFAULT 0,
    next_attempt_at timestamptz NOT NULL DEFAULT now(),
    last_error text
);
CREATE INDEX idp_jobs_due ON idp_jobs (next_attempt_at);

-- +goose Down
DROP TABLE idp_jobs, identities;
ALTER TABLE persons DROP COLUMN identities_version, DROP COLUMN account_error, DROP COLUMN account_state;
