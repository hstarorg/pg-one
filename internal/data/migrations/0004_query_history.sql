CREATE TABLE query_history (
    id TEXT PRIMARY KEY,
    server_id TEXT NOT NULL REFERENCES servers (id),
    database_id TEXT NOT NULL,
    database_name TEXT NOT NULL,
    admin_id INTEGER NOT NULL REFERENCES admins (id),
    kind TEXT NOT NULL CHECK (kind IN ('sql', 'preview')),
    sql_text TEXT NOT NULL,
    target_snapshot TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('succeeded', 'rejected', 'failed', 'cancelled')),
    duration_ms INTEGER NOT NULL DEFAULT 0,
    returned_rows INTEGER NOT NULL DEFAULT 0,
    truncated INTEGER NOT NULL DEFAULT 0 CHECK (truncated IN (0, 1)),
    error_code TEXT,
    error_message TEXT,
    created_at INTEGER NOT NULL,
    finished_at INTEGER NOT NULL,
    FOREIGN KEY (server_id, database_id) REFERENCES database_refs (server_id, id)
) STRICT;

CREATE INDEX query_history_server_created_at
    ON query_history (server_id, created_at DESC, id DESC);

CREATE INDEX query_history_server_db_created_at
    ON query_history (server_id, database_id, created_at DESC, id DESC);
