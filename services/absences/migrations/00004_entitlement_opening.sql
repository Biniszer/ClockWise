-- +goose Up
ALTER TABLE leave_entitlements
    ADD COLUMN carried_over_minutes integer CHECK (carried_over_minutes >= 0),
    ADD COLUMN used_outside_minutes integer NOT NULL DEFAULT 0 CHECK (used_outside_minutes >= 0),
    ADD COLUMN on_demand_used_outside integer NOT NULL DEFAULT 0 CHECK (on_demand_used_outside BETWEEN 0 AND 4);
ALTER TABLE persons_copy ADD COLUMN employee_number text;
CREATE INDEX persons_copy_employee_number ON persons_copy (employee_number);
UPDATE persons_copy SET version = 0;
DELETE FROM consumer_offsets WHERE topic = 'organization.persons';

-- +goose Down
DROP INDEX persons_copy_employee_number;
ALTER TABLE persons_copy DROP COLUMN employee_number;
ALTER TABLE leave_entitlements DROP COLUMN carried_over_minutes, DROP COLUMN used_outside_minutes, DROP COLUMN on_demand_used_outside;
