-- A paused import can replace the queue row during an earlier HTTP call.
-- Keep the revision owed per destination, or an empty string for no work.
ALTER TABLE refresh_pending ADD COLUMN destination_revisions TEXT NOT NULL DEFAULT '{}';
ALTER TABLE refresh_held ADD COLUMN music_sources TEXT NOT NULL DEFAULT '[]';

-- Receipts live only as long as the work they cover. New activity replaces
-- the queue row, even when it arrives at the same time in the same folder.
CREATE TABLE pending_delivery_receipts (
    connection_id VARCHAR(64) NOT NULL,
    folder TEXT NOT NULL,
    server_id VARCHAR(64) NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
    server_revision TEXT NOT NULL,
    sent_at TEXT NOT NULL,
    gone BOOLEAN NOT NULL,
    PRIMARY KEY (connection_id, folder, server_id),
    FOREIGN KEY (connection_id, folder) REFERENCES refresh_pending(connection_id, folder) ON DELETE CASCADE
);

CREATE INDEX pending_delivery_server ON pending_delivery_receipts (server_id, folder);

CREATE TABLE held_delivery_receipts (
    server_id VARCHAR(64) NOT NULL,
    folder TEXT NOT NULL,
    server_revision TEXT NOT NULL,
    sent_at TEXT NOT NULL,
    gone BOOLEAN NOT NULL,
    PRIMARY KEY (server_id, folder),
    FOREIGN KEY (server_id, folder) REFERENCES refresh_held(server_id, folder) ON DELETE CASCADE
);
