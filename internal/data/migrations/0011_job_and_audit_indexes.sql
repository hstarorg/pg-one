CREATE INDEX IF NOT EXISTS audit_events_server_job_created_at
    ON audit_events (server_id, job_id, created_at ASC, id ASC);

CREATE INDEX IF NOT EXISTS jobs_server_status_kind
    ON jobs (server_id, status, kind);

CREATE INDEX IF NOT EXISTS query_history_created_at
    ON query_history (created_at);

CREATE INDEX IF NOT EXISTS sessions_expires_at
    ON sessions (expires_at);
