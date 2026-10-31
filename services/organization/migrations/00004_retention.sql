-- +goose Up
ALTER TABLE persons ADD COLUMN created_at timestamptz NOT NULL DEFAULT now();
ALTER TABLE idp_jobs DROP CONSTRAINT idp_jobs_person_id_fkey;
ALTER TABLE idp_jobs ADD COLUMN kind text NOT NULL DEFAULT 'create_account'
    CHECK (kind IN ('create_account', 'delete_account'));
ALTER TABLE idp_jobs ADD COLUMN subject text;

-- +goose Down
ALTER TABLE idp_jobs DROP COLUMN subject, DROP COLUMN kind;
ALTER TABLE idp_jobs ADD CONSTRAINT idp_jobs_person_id_fkey FOREIGN KEY (person_id) REFERENCES persons;
ALTER TABLE persons DROP COLUMN created_at;
