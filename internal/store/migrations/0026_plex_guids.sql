-- Plex GUIDs identify titles across rescans; ratingKeys identify replaceable server rows and are never stored.
CREATE TABLE plex_guids (
    server_id VARCHAR(64) NOT NULL,
    library_id TEXT NOT NULL,
    identity TEXT NOT NULL,
    guid TEXT NOT NULL,
    observed_at TEXT NOT NULL,
    PRIMARY KEY (server_id, library_id, identity),
    FOREIGN KEY (server_id, library_id) REFERENCES connection_libraries(connection_id, id) ON DELETE CASCADE
);
