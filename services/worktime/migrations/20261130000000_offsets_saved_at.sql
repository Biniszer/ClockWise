ALTER TABLE consumer_offsets ADD COLUMN saved_at timestamptz NOT NULL DEFAULT now();
