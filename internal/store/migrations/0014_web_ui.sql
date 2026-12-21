-- Display-only receipts start absent. Historical passes and Lidarr deliveries
-- cannot be inferred from existing confirmation or event records.
CREATE TABLE confirmation_passes (
    server_id TEXT PRIMARY KEY REFERENCES connections(id) ON DELETE CASCADE,
    server_revision TEXT NOT NULL,
    last_pass_at TEXT NOT NULL
);

CREATE TABLE lidarr_refresh_receipts (
    server_id TEXT NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
    folder TEXT NOT NULL,
    sent_at TEXT NOT NULL,
    PRIMARY KEY (server_id, folder)
);
