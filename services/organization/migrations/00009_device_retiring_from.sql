-- +goose Up
ALTER TABLE devices ADD COLUMN retiring_from timestamptz;
UPDATE devices SET retiring_from = now() WHERE status = 'retiring';
ALTER TABLE devices ADD CONSTRAINT devices_retiring_from_check CHECK ((status = 'retiring') = (retiring_from IS NOT NULL));

-- +goose Down
ALTER TABLE devices DROP COLUMN retiring_from;
