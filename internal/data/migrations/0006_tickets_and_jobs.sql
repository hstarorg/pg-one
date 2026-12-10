CREATE TABLE jobs (
    id TEXT PRIMARY KEY,
    server_id TEXT NOT NULL REFERENCES servers (id),
    database_id TEXT,
    kind TEXT NOT NULL CHECK (kind IN ('ticket', 'admin_action', 'backup')),
    status TEXT NOT NULL CHECK (status IN ('queued', 'running', 'succeeded', 'failed', 'cancelled', 'skipped', 'needs_reconciliation')),
    actor_type TEXT NOT NULL CHECK (actor_type IN ('admin', 'scheduler', 'system')),
    actor_name TEXT NOT NULL,
    operation_key TEXT NOT NULL,
    request_hash TEXT NOT NULL,
    payload TEXT NOT NULL,
    target_snapshot TEXT NOT NULL,
    available_at INTEGER NOT NULL,
    claimed_at INTEGER,
    lease_id TEXT,
    lease_owner TEXT,
    lease_expires_at INTEGER,
    cancel_requested_at INTEGER,
    finished_at INTEGER,
    duration_ms INTEGER,
    result_json TEXT,
    error_code TEXT,
    error_summary TEXT,
    reconciled_by TEXT,
    reconciled_at INTEGER,
    reconciliation_note TEXT,
    created_at INTEGER NOT NULL,
    UNIQUE (server_id, kind, operation_key),
    FOREIGN KEY (server_id, database_id) REFERENCES database_refs (server_id, id)
) STRICT;

CREATE INDEX jobs_status_available_created
    ON jobs (status, available_at, created_at);

CREATE INDEX jobs_server_created
    ON jobs (server_id, created_at DESC, id DESC);

CREATE TABLE tickets (
    id TEXT PRIMARY KEY,
    number INTEGER NOT NULL UNIQUE,
    server_id TEXT NOT NULL REFERENCES servers (id),
    database_id TEXT NOT NULL,
    database_name TEXT NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('DDL', 'DML')),
    title TEXT NOT NULL,
    reason TEXT NOT NULL,
    sql_text TEXT NOT NULL,
    rollback_sql TEXT,
    parent_ticket_number INTEGER,
    config_json TEXT NOT NULL,
    review_json TEXT NOT NULL,
    revision INTEGER NOT NULL DEFAULT 1,
    submitted_at INTEGER,
    job_id TEXT UNIQUE REFERENCES jobs (id),
    target_snapshot TEXT,
    execution_role TEXT NOT NULL,
    created_by TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    FOREIGN KEY (server_id, database_id) REFERENCES database_refs (server_id, id)
) STRICT;

CREATE INDEX tickets_server_created
    ON tickets (server_id, created_at DESC, number DESC);

CREATE INDEX tickets_server_db_created
    ON tickets (server_id, database_id, created_at DESC, number DESC);
