-- Endpoint revisions reject health observations from a replaced connection.
ALTER TABLE connections ADD COLUMN revision TEXT NOT NULL DEFAULT '';

CREATE TABLE server_health (
    connection_id VARCHAR(64) PRIMARY KEY REFERENCES connections(id) ON DELETE CASCADE,
    connection_revision TEXT NOT NULL,
    failures INTEGER NOT NULL DEFAULT 0,
    unhealthy BOOLEAN NOT NULL DEFAULT FALSE,
    build TEXT NOT NULL DEFAULT '',
    refresh_capable BOOLEAN NOT NULL DEFAULT FALSE,
    item_files BOOLEAN NOT NULL DEFAULT FALSE,
    refresh_status TEXT NOT NULL DEFAULT 'unproven',
    item_files_status TEXT NOT NULL DEFAULT 'unproven',
    probe_title_id TEXT NOT NULL DEFAULT '',
    outage_id TEXT NOT NULL DEFAULT '',
    available_since TEXT NOT NULL DEFAULT '',
    down_emitted BOOLEAN NOT NULL DEFAULT FALSE
);

CREATE TABLE refresh_held (
    server_id VARCHAR(64) NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
    folder TEXT NOT NULL,
    activity_at TEXT NOT NULL,
    revision TEXT NOT NULL,
    PRIMARY KEY (server_id, folder)
);
