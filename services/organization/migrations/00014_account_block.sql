-- +goose Up
ALTER TABLE persons DROP CONSTRAINT persons_account_state_check;
ALTER TABLE persons ADD CONSTRAINT persons_account_state_check
    CHECK (account_state IN ('none', 'pending', 'invited', 'failed', 'active', 'blocked'));
ALTER TABLE idp_jobs DROP CONSTRAINT idp_jobs_kind_check;
ALTER TABLE idp_jobs ADD CONSTRAINT idp_jobs_kind_check
    CHECK (kind IN ('create_account', 'delete_account', 'deactivate_device', 'sync_block'));

-- +goose Down
DELETE FROM idp_jobs WHERE kind = 'sync_block';
ALTER TABLE idp_jobs DROP CONSTRAINT idp_jobs_kind_check;
ALTER TABLE idp_jobs ADD CONSTRAINT idp_jobs_kind_check
    CHECK (kind IN ('create_account', 'delete_account', 'deactivate_device'));
UPDATE persons SET account_state = 'invited' WHERE account_state IN ('active', 'blocked');
ALTER TABLE persons DROP CONSTRAINT persons_account_state_check;
ALTER TABLE persons ADD CONSTRAINT persons_account_state_check
    CHECK (account_state IN ('none', 'pending', 'invited', 'failed'));
