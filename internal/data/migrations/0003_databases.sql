CREATE TABLE database_refs (
    id TEXT PRIMARY KEY,
    server_id TEXT NOT NULL REFERENCES servers (id),
    postgres_oid INTEGER NOT NULL,
    name TEXT NOT NULL,
    owner_name TEXT NOT NULL,
    last_seen_at INTEGER NOT NULL,
    retired_at INTEGER,
    UNIQUE (server_id, id)
) STRICT;

CREATE UNIQUE INDEX database_refs_active_oid
    ON database_refs (server_id, postgres_oid)
    WHERE retired_at IS NULL;

CREATE INDEX database_refs_server_active
    ON database_refs (server_id, retired_at, name);
