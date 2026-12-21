-- New activity enters this queue in the same transaction as its event log row.
-- Existing history is intentionally not replayed into targeted refreshes.
CREATE TABLE refresh_pending (
    connection_id VARCHAR(64) NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
    folder TEXT NOT NULL,
    activity_at TEXT NOT NULL,
    revision VARCHAR(64) NOT NULL,
    PRIMARY KEY (connection_id, folder)
);

CREATE INDEX refresh_pending_folder ON refresh_pending (folder, connection_id);
