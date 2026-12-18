CREATE TABLE audit_events (
    id TEXT PRIMARY KEY,
    server_id TEXT REFERENCES servers (id),
    database_id TEXT,
    job_id TEXT,
    actor_type TEXT NOT NULL CHECK (actor_type IN ('admin', 'scheduler', 'system')),
    actor_name TEXT NOT NULL,
    action TEXT NOT NULL,
    outcome TEXT NOT NULL CHECK (outcome IN ('succeeded', 'failed')),
    target TEXT NOT NULL,
    target_snapshot TEXT,
    detail TEXT NOT NULL,
    created_at INTEGER NOT NULL
) STRICT;

CREATE INDEX audit_events_server_created_at
    ON audit_events (server_id, created_at DESC, id DESC);
