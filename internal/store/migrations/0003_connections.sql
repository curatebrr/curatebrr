CREATE TABLE connections (
    id VARCHAR(64) PRIMARY KEY NOT NULL,
    kind VARCHAR(32) NOT NULL,
    name TEXT NOT NULL,
    url BLOB NOT NULL,
    profile_id TEXT NOT NULL,
    mapping_from TEXT NOT NULL,
    mapping_to TEXT NOT NULL,
    credential BLOB NOT NULL
);

CREATE TABLE connection_libraries (
    connection_id VARCHAR(64) NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
    id TEXT NOT NULL,
    name TEXT NOT NULL,
    paths TEXT NOT NULL,
    selected BOOLEAN NOT NULL,
    PRIMARY KEY (connection_id, id)
);
