-- +goose Up
ALTER TABLE devices_copy ADD COLUMN name text NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE devices_copy DROP COLUMN name;
