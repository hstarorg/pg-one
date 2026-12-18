ALTER TABLE backup_runs RENAME TO backup_runs_before_restore_drills;

CREATE TABLE backup_runs (
    id TEXT PRIMARY KEY,
    server_id TEXT NOT NULL,
    repository_id TEXT NOT NULL,
    job_id TEXT NOT NULL UNIQUE REFERENCES jobs (id),
    schedule_id TEXT REFERENCES backup_schedules (id),
    scheduled_for INTEGER,
    source TEXT NOT NULL CHECK (source IN ('manual', 'schedule', 'system')),
    action TEXT NOT NULL CHECK (action IN ('verify_and_init', 'backup', 'sync_info', 'restore_drill')),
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

INSERT INTO backup_runs SELECT * FROM backup_runs_before_restore_drills;
DROP TABLE backup_runs_before_restore_drills;

CREATE INDEX backup_runs_server_created
    ON backup_runs (server_id, created_at DESC, id DESC);
