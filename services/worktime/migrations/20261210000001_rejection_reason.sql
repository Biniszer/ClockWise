ALTER TABLE correction_requests ADD COLUMN rejection_reason text CHECK (rejection_reason <> '');
