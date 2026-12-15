-- +goose Up
CREATE TABLE time_bank_copy (
    employment_id uuid PRIMARY KEY,
    person_id uuid NOT NULL,
    balance_minutes bigint NOT NULL,
    as_of date NOT NULL,
    version bigint NOT NULL
);

-- +goose Down
DROP TABLE time_bank_copy;
