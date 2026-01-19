-- Jobs table
CREATE TABLE IF NOT EXISTS jobs (
    id TEXT PRIMARY KEY,
    start_url TEXT NOT NULL,
    max_depth INTEGER NOT NULL,
    state INTEGER NOT NULL,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    options TEXT NOT NULL,
    progress_total INTEGER DEFAULT 0,
    progress_processed INTEGER DEFAULT 0,
    progress_failed INTEGER DEFAULT 0
);

-- URL Failure Log Table (append-only)
CREATE TABLE IF NOT EXISTS url_failure_log (
    job_id TEXT NOT NULL,
    url TEXT NOT NULL,
    error_message TEXT NOT NULL
);

-- Index for failure log queries
CREATE INDEX IF NOT EXISTS idx_failure_log_job_id ON url_failure_log(job_id);

-- Created at index for sorting
CREATE INDEX IF NOT EXISTS idx_jobs_created_at ON jobs(created_at DESC);
