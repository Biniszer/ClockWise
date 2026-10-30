TRUNCATE plans_copy;
ALTER TABLE plans_copy DROP COLUMN days;
ALTER TABLE plans_copy ADD COLUMN days bytea NOT NULL;

CREATE INDEX attendance_events_copy_covering
    ON attendance_events_copy (person_id, at) INCLUDE (id, kind, uncertain, remote);
DROP INDEX attendance_events_copy_person_at;
