CREATE TABLE identities_copy (
    person_id uuid PRIMARY KEY,
    subjects text[] NOT NULL,
    version bigint NOT NULL
);
CREATE INDEX identities_copy_subjects ON identities_copy USING gin (subjects);
