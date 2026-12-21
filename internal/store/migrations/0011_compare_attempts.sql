CREATE TABLE library_compare_attempts (
    server_id TEXT PRIMARY KEY REFERENCES connections(id) ON DELETE CASCADE,
    server_revision TEXT NOT NULL,
    attempted_at TEXT NOT NULL
);
