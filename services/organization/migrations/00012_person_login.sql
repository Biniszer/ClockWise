-- +goose Up
ALTER TABLE persons ADD COLUMN login text UNIQUE;

-- +goose Down
ALTER TABLE persons DROP COLUMN login;
