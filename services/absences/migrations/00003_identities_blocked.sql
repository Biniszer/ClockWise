-- +goose Up
ALTER TABLE identities_copy ADD COLUMN blocked boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE identities_copy DROP COLUMN blocked;
