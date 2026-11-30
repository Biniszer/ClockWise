-- +goose Up
-- +goose StatementBegin
CREATE FUNCTION set_changed_at() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.changed_at := now();
    RETURN NEW;
END $$;
-- +goose StatementEnd
ALTER TABLE persons ADD COLUMN changed_at timestamptz NOT NULL DEFAULT now();
CREATE TRIGGER persons_changed_at BEFORE INSERT OR UPDATE ON persons FOR EACH ROW EXECUTE FUNCTION set_changed_at();
CREATE INDEX persons_changed_at ON persons (changed_at, id);
ALTER TABLE departments ADD COLUMN changed_at timestamptz NOT NULL DEFAULT now();
CREATE TRIGGER departments_changed_at BEFORE INSERT OR UPDATE ON departments FOR EACH ROW EXECUTE FUNCTION set_changed_at();
CREATE INDEX departments_changed_at ON departments (changed_at, id);
ALTER TABLE employments ADD COLUMN changed_at timestamptz NOT NULL DEFAULT now();
CREATE TRIGGER employments_changed_at BEFORE INSERT OR UPDATE ON employments FOR EACH ROW EXECUTE FUNCTION set_changed_at();
CREATE INDEX employments_changed_at ON employments (changed_at, id);
ALTER TABLE roles ADD COLUMN changed_at timestamptz NOT NULL DEFAULT now();
CREATE TRIGGER roles_changed_at BEFORE INSERT OR UPDATE ON roles FOR EACH ROW EXECUTE FUNCTION set_changed_at();
CREATE INDEX roles_changed_at ON roles (changed_at, id);
ALTER TABLE role_assignments ADD COLUMN changed_at timestamptz NOT NULL DEFAULT now();
CREATE TRIGGER role_assignments_changed_at BEFORE INSERT OR UPDATE ON role_assignments FOR EACH ROW EXECUTE FUNCTION set_changed_at();
CREATE INDEX role_assignments_changed_at ON role_assignments (changed_at, id);
ALTER TABLE holidays ADD COLUMN changed_at timestamptz NOT NULL DEFAULT now();
CREATE TRIGGER holidays_changed_at BEFORE INSERT OR UPDATE ON holidays FOR EACH ROW EXECUTE FUNCTION set_changed_at();
CREATE INDEX holidays_changed_at ON holidays (changed_at, year);
ALTER TABLE badges ADD COLUMN changed_at timestamptz NOT NULL DEFAULT now();
CREATE TRIGGER badges_changed_at BEFORE INSERT OR UPDATE ON badges FOR EACH ROW EXECUTE FUNCTION set_changed_at();
CREATE INDEX badges_changed_at ON badges (changed_at, id);
ALTER TABLE badge_keys ADD COLUMN changed_at timestamptz NOT NULL DEFAULT now();
CREATE TRIGGER badge_keys_changed_at BEFORE INSERT OR UPDATE ON badge_keys FOR EACH ROW EXECUTE FUNCTION set_changed_at();
CREATE INDEX badge_keys_changed_at ON badge_keys (changed_at, id);
ALTER TABLE devices ADD COLUMN changed_at timestamptz NOT NULL DEFAULT now();
CREATE TRIGGER devices_changed_at BEFORE INSERT OR UPDATE ON devices FOR EACH ROW EXECUTE FUNCTION set_changed_at();
CREATE INDEX devices_changed_at ON devices (changed_at, id);

-- +goose Down
DROP TRIGGER persons_changed_at ON persons;
ALTER TABLE persons DROP COLUMN changed_at;
DROP TRIGGER departments_changed_at ON departments;
ALTER TABLE departments DROP COLUMN changed_at;
DROP TRIGGER employments_changed_at ON employments;
ALTER TABLE employments DROP COLUMN changed_at;
DROP TRIGGER roles_changed_at ON roles;
ALTER TABLE roles DROP COLUMN changed_at;
DROP TRIGGER role_assignments_changed_at ON role_assignments;
ALTER TABLE role_assignments DROP COLUMN changed_at;
DROP TRIGGER holidays_changed_at ON holidays;
ALTER TABLE holidays DROP COLUMN changed_at;
DROP TRIGGER badges_changed_at ON badges;
ALTER TABLE badges DROP COLUMN changed_at;
DROP TRIGGER badge_keys_changed_at ON badge_keys;
ALTER TABLE badge_keys DROP COLUMN changed_at;
DROP TRIGGER devices_changed_at ON devices;
ALTER TABLE devices DROP COLUMN changed_at;
DROP FUNCTION set_changed_at();
