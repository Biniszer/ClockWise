-- +goose Up
CREATE TABLE closings_copy (
    employment_id uuid NOT NULL,
    period_from date NOT NULL,
    period_to date NOT NULL,
    person_id uuid NOT NULL,
    state text NOT NULL,
    measures jsonb NOT NULL,
    bank_balance bigint NOT NULL,
    bank_payout bigint NOT NULL,
    closed_at timestamptz,
    version bigint NOT NULL,
    PRIMARY KEY (employment_id, period_from)
);

-- +goose Down
DROP TABLE closings_copy;
