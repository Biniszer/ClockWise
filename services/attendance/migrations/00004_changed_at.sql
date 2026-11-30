-- +goose Up
-- +goose StatementBegin
CREATE FUNCTION set_changed_at() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.changed_at := now();
    RETURN NEW;
END $$;
-- +goose StatementEnd
ALTER TABLE attendance_events ADD COLUMN changed_at timestamptz NOT NULL DEFAULT now();
CREATE TRIGGER attendance_events_changed_at BEFORE INSERT OR UPDATE ON attendance_events
    FOR EACH ROW EXECUTE FUNCTION set_changed_at();
CREATE INDEX attendance_events_changed_at ON attendance_events (changed_at, id);
ALTER TABLE consumer_offsets ADD COLUMN saved_at timestamptz NOT NULL DEFAULT now();

-- +goose Down
ALTER TABLE consumer_offsets DROP COLUMN saved_at;
DROP TRIGGER attendance_events_changed_at ON attendance_events;
ALTER TABLE attendance_events DROP COLUMN changed_at;
DROP FUNCTION set_changed_at();
