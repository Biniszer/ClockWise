-- +goose Up
ALTER TABLE devices ADD COLUMN subject text UNIQUE;
ALTER TABLE devices ADD COLUMN idp_key_id text;

CREATE TABLE pairing_codes (
    code_hash bytea PRIMARY KEY,
    device_id uuid NOT NULL UNIQUE REFERENCES devices,
    expires_at timestamptz NOT NULL
);

ALTER TABLE idp_jobs ALTER COLUMN person_id DROP NOT NULL;
ALTER TABLE idp_jobs DROP CONSTRAINT idp_jobs_kind_check;
ALTER TABLE idp_jobs ADD CONSTRAINT idp_jobs_kind_check
    CHECK (kind IN ('create_account', 'delete_account', 'deactivate_device'));

-- +goose Down
DELETE FROM idp_jobs WHERE kind = 'deactivate_device';
ALTER TABLE idp_jobs DROP CONSTRAINT idp_jobs_kind_check;
ALTER TABLE idp_jobs ADD CONSTRAINT idp_jobs_kind_check CHECK (kind IN ('create_account', 'delete_account'));
ALTER TABLE idp_jobs ALTER COLUMN person_id SET NOT NULL;
DROP TABLE pairing_codes;
ALTER TABLE devices DROP COLUMN idp_key_id, DROP COLUMN subject;
