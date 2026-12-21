-- Desired observations travel with the existing folder queue, including holds.
-- A new activity revision fences passes still reading an older observation.
ALTER TABLE refresh_held ADD COLUMN retry BOOLEAN NOT NULL DEFAULT FALSE;

CREATE TABLE refresh_targets (
    connection_id VARCHAR(64) NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
    folder TEXT NOT NULL,
    title_id BIGINT NOT NULL,
    revision TEXT NOT NULL,
    absent TEXT NOT NULL,
    removal BOOLEAN NOT NULL,
    fallback_folder TEXT NOT NULL,
    PRIMARY KEY (connection_id, folder, title_id)
);

CREATE TABLE refresh_confirmations (
    server_id VARCHAR(64) NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
    connection_id VARCHAR(64) NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
    folder TEXT NOT NULL,
    title_id BIGINT NOT NULL,
    target_revision TEXT NOT NULL,
    server_revision TEXT NOT NULL,
    record TEXT NOT NULL,
    state TEXT NOT NULL,
    PRIMARY KEY (server_id, connection_id, folder, title_id)
);

CREATE INDEX refresh_confirmations_state ON refresh_confirmations (state, server_id, folder);

-- The two halves of a rename share an accepted retry at the new location.
CREATE TABLE refresh_retry_receipts (
    server_id VARCHAR(64) NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
    folder TEXT NOT NULL,
    server_revision TEXT NOT NULL,
    sent_at TEXT NOT NULL,
    PRIMARY KEY (server_id, folder)
);
