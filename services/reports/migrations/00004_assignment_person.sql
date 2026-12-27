-- +goose Up
ALTER TABLE role_assignments_copy ADD COLUMN person_id uuid;
UPDATE role_assignments_copy a SET person_id = e.person_id FROM employments_copy e WHERE e.id = a.employment_id;

-- +goose Down
ALTER TABLE role_assignments_copy DROP COLUMN person_id;
