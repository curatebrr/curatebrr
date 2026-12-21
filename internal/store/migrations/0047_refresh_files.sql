CREATE TABLE refresh_files (
    server_id VARCHAR(64) NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
    connection_id VARCHAR(64) NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
    folder TEXT NOT NULL,
    title_id BIGINT NOT NULL,
    path TEXT NOT NULL,
    revision VARCHAR(64) NOT NULL,
    sent BOOLEAN NOT NULL DEFAULT FALSE,
    PRIMARY KEY (server_id, folder, connection_id, title_id, path)
);

CREATE INDEX refresh_files_revision ON refresh_files (server_id, revision);
