CREATE TABLE backup_agents (
    id TEXT PRIMARY KEY,
    server_id TEXT NOT NULL UNIQUE REFERENCES servers (id),
    token_prefix TEXT NOT NULL,
    token_hash TEXT NOT NULL UNIQUE,
    hostname TEXT,
    pgbackrest_version TEXT,
    pg_data_path TEXT,
    system_identifier TEXT,
    last_seen_at INTEGER,
    rotated_at INTEGER NOT NULL,
    created_at INTEGER NOT NULL
) STRICT;

CREATE TABLE backup_repositories (
    id TEXT PRIMARY KEY,
    server_id TEXT NOT NULL REFERENCES servers (id),
    stanza TEXT NOT NULL,
    repo_number INTEGER NOT NULL DEFAULT 1,
    kind TEXT NOT NULL CHECK (kind IN ('disk', 's3')),
    config_json TEXT NOT NULL,
    credential_ref TEXT,
    retention_full INTEGER NOT NULL DEFAULT 2,
    wal_archive_ok INTEGER NOT NULL DEFAULT 0 CHECK (wal_archive_ok IN (0, 1)),
    status TEXT NOT NULL CHECK (status IN ('unconfigured', 'verifying', 'active', 'check_failed')),
    verified_at INTEGER,
    last_info_at INTEGER,
    last_error TEXT,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    retired_at INTEGER,
    UNIQUE (server_id, id)
) STRICT;

CREATE UNIQUE INDEX backup_repositories_active_server
    ON backup_repositories (server_id)
    WHERE retired_at IS NULL;

CREATE TABLE backup_schedules (
    id TEXT PRIMARY KEY,
    server_id TEXT NOT NULL,
    repository_id TEXT NOT NULL,
    backup_type TEXT NOT NULL CHECK (backup_type IN ('full', 'diff')),
    week_days_json TEXT NOT NULL,
    local_time TEXT NOT NULL,
    timezone TEXT NOT NULL,
    enabled INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
    next_run_at INTEGER,
    last_triggered_for INTEGER,
    updated_at INTEGER NOT NULL,
    UNIQUE (repository_id, backup_type),
    FOREIGN KEY (server_id, repository_id) REFERENCES backup_repositories (server_id, id)
) STRICT;

CREATE INDEX backup_schedules_enabled_next
    ON backup_schedules (enabled, next_run_at);

CREATE TABLE backup_sets (
    id TEXT PRIMARY KEY,
    server_id TEXT NOT NULL,
    repository_id TEXT NOT NULL,
    label TEXT NOT NULL,
    backup_type TEXT NOT NULL CHECK (backup_type IN ('full', 'diff', 'incr')),
    parent_label TEXT,
    started_at INTEGER NOT NULL,
    stopped_at INTEGER,
    size_bytes INTEGER NOT NULL DEFAULT 0,
    repo_size_bytes INTEGER NOT NULL DEFAULT 0,
    archive_start TEXT,
    archive_stop TEXT,
    availability TEXT NOT NULL CHECK (availability IN ('available', 'expired', 'missing')),
    observed_at INTEGER NOT NULL,
    UNIQUE (server_id, id),
    UNIQUE (repository_id, label),
    FOREIGN KEY (server_id, repository_id) REFERENCES backup_repositories (server_id, id)
) STRICT;

CREATE INDEX backup_sets_repo_started
    ON backup_sets (repository_id, started_at DESC);

CREATE TABLE backup_runs (
    id TEXT PRIMARY KEY,
    server_id TEXT NOT NULL,
    repository_id TEXT NOT NULL,
    job_id TEXT NOT NULL UNIQUE REFERENCES jobs (id),
    schedule_id TEXT REFERENCES backup_schedules (id),
    scheduled_for INTEGER,
    source TEXT NOT NULL CHECK (source IN ('manual', 'schedule', 'system')),
    action TEXT NOT NULL CHECK (action IN ('verify_and_init', 'backup', 'sync_info')),
    requested_type TEXT,
    actual_type TEXT,
    backup_set_id TEXT REFERENCES backup_sets (id),
    repository_snapshot TEXT NOT NULL,
    log_excerpt TEXT,
    skip_reason TEXT,
    created_at INTEGER NOT NULL,
    UNIQUE (schedule_id, scheduled_for),
    FOREIGN KEY (server_id, repository_id) REFERENCES backup_repositories (server_id, id)
) STRICT;

CREATE INDEX backup_runs_server_created
    ON backup_runs (server_id, created_at DESC, id DESC);

CREATE TABLE restore_drills (
    id TEXT PRIMARY KEY,
    server_id TEXT NOT NULL,
    backup_set_id TEXT NOT NULL,
    verified_by TEXT NOT NULL,
    verified_at INTEGER NOT NULL,
    outcome TEXT NOT NULL CHECK (outcome IN ('succeeded', 'failed')),
    notes TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    FOREIGN KEY (server_id, backup_set_id) REFERENCES backup_sets (server_id, id)
) STRICT;

CREATE INDEX restore_drills_set_verified
    ON restore_drills (backup_set_id, verified_at DESC);
