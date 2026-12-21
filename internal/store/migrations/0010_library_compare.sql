ALTER TABLE connection_libraries ADD COLUMN type TEXT NOT NULL DEFAULT '';
ALTER TABLE refresh_confirmations ADD COLUMN origin TEXT NOT NULL DEFAULT '';
ALTER TABLE refresh_targets ADD COLUMN compare_record TEXT NOT NULL DEFAULT '';
ALTER TABLE refresh_held ADD COLUMN compare_only BOOLEAN NOT NULL DEFAULT FALSE;
CREATE TABLE library_files (
    server_id TEXT NOT NULL,
    library_id TEXT NOT NULL,
    path TEXT NOT NULL,
    size BIGINT NOT NULL,
    observed_at TEXT NOT NULL,
    PRIMARY KEY (server_id, library_id, path),
    FOREIGN KEY (server_id, library_id) REFERENCES connection_libraries(connection_id, id) ON DELETE CASCADE
);
CREATE TABLE library_compares (
    server_id TEXT PRIMARY KEY REFERENCES connections(id) ON DELETE CASCADE,
    server_revision TEXT NOT NULL,
    completed_at TEXT NOT NULL,
    local_date TEXT NOT NULL,
    sources TEXT NOT NULL
);
CREATE TABLE compare_summaries (
    server_id TEXT NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
    event_id TEXT NOT NULL,
    summary TEXT NOT NULL,
    PRIMARY KEY (server_id, event_id)
);
CREATE TABLE compare_summary_receipts (
    server_id TEXT NOT NULL,
    event_id TEXT NOT NULL,
    discord_id TEXT NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
    PRIMARY KEY (server_id, event_id, discord_id),
    FOREIGN KEY (server_id, event_id) REFERENCES compare_summaries(server_id, event_id) ON DELETE CASCADE
);
