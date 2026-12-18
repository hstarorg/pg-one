CREATE TABLE servers (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    host TEXT NOT NULL,
    port INTEGER NOT NULL CHECK (port BETWEEN 1 AND 65535),
    maintenance_database TEXT NOT NULL,
    tls_mode TEXT NOT NULL CHECK (tls_mode IN ('disable', 'prefer', 'require', 'verify-ca', 'verify-full')),
    ca_ref TEXT,
    system_identifier TEXT,
    pg_version TEXT,
    probe_json TEXT,
    target_revision INTEGER NOT NULL DEFAULT 1,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    retired_at INTEGER
) STRICT;

CREATE INDEX servers_active_created_at ON servers (retired_at, created_at);

CREATE TABLE server_connections (
    id TEXT PRIMARY KEY,
    server_id TEXT NOT NULL REFERENCES servers (id),
    purpose TEXT NOT NULL CHECK (purpose IN ('admin', 'query')),
    username TEXT NOT NULL,
    credential_ciphertext TEXT NOT NULL,
    revision INTEGER NOT NULL DEFAULT 1,
    updated_at INTEGER NOT NULL,
    UNIQUE (server_id, purpose)
) STRICT;
