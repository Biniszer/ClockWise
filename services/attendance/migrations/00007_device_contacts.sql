-- +goose Up
CREATE TABLE device_contacts (
    device_id uuid PRIMARY KEY,
    last_contact_at timestamptz NOT NULL,
    last_batch_at timestamptz
);

-- +goose Down
DROP TABLE device_contacts;
