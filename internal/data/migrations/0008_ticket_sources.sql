ALTER TABLE tickets
    ADD COLUMN source TEXT NOT NULL DEFAULT 'manual'
    CHECK (source IN ('manual', 'ui_catalog', 'ui_role'));

ALTER TABLE tickets
    ADD COLUMN action_tag TEXT;

ALTER TABLE jobs
    ADD COLUMN ephemeral_secret_ciphertext TEXT;

CREATE INDEX tickets_server_source_created
    ON tickets (server_id, source, created_at DESC, number DESC);
