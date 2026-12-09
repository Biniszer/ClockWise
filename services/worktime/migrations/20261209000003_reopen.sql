ALTER TABLE closings
    ADD COLUMN reopened_by uuid,
    ADD COLUMN reopened_at timestamptz,
    ADD COLUMN reopen_reason text;
