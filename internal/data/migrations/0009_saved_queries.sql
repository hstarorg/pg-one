CREATE TABLE saved_queries (
    id TEXT PRIMARY KEY,
    server_id TEXT NOT NULL,
    database_id TEXT NOT NULL,
    name TEXT NOT NULL,
    sql_text TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    FOREIGN KEY (server_id, database_id) REFERENCES database_refs (server_id, id)
) STRICT;

CREATE INDEX saved_queries_server_created_at
    ON saved_queries (server_id, created_at DESC, id DESC);
