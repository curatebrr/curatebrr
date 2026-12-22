CREATE TABLE library_file_identities (
    server_id TEXT NOT NULL,
    series BOOLEAN NOT NULL,
    identity TEXT NOT NULL,
    library_id TEXT NOT NULL,
    path TEXT NOT NULL,
    PRIMARY KEY (server_id, series, identity, library_id, path),
    FOREIGN KEY (server_id, library_id, path)
        REFERENCES library_files(server_id, library_id, path) ON DELETE CASCADE
);

CREATE INDEX library_file_identities_file ON library_file_identities(server_id, library_id, path);
