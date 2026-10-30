CREATE TABLE report_jobs (
    id uuid PRIMARY KEY,
    persons uuid[] NOT NULL,
    range daterange NOT NULL,
    status text NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'running', 'done', 'failed')),
    attempts integer NOT NULL DEFAULT 0,
    started_at timestamptz,
    finished_at timestamptz,
    result_url text,
    error text,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX report_jobs_queued ON report_jobs (created_at) WHERE status = 'queued';
