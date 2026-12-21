-- A Lidarr import owes one targeted album read per Plex server once that
-- server accepted the folder refresh. Expected holds Lidarr's release scope
-- after its first read, so later passes do not ask Lidarr again. Reads counts
-- the first three readable attempts; three moves the check to daily reads.
-- A retired check keeps
-- the last checked import so a later folder refresh cannot owe it again.
CREATE TABLE album_checks (
    server_id VARCHAR(64) NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
    connection_id VARCHAR(64) NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
    release_group TEXT NOT NULL,
    arr_generation BIGINT NOT NULL,
    server_revision TEXT NOT NULL,
    artist_id TEXT NOT NULL,
    artist_name TEXT NOT NULL,
    title TEXT NOT NULL,
    folder TEXT NOT NULL,
    import_id TEXT NOT NULL,
    imported_at BIGINT NOT NULL,
    sent_at TEXT NOT NULL,
    due_at TEXT NOT NULL,
    expected TEXT NOT NULL,
    reads INTEGER NOT NULL,
    retired BOOLEAN NOT NULL DEFAULT FALSE,
    revision TEXT NOT NULL,
    PRIMARY KEY (server_id, connection_id, release_group)
);

CREATE INDEX album_checks_import ON album_checks (import_id);

-- The first time a Plex server held an imported album complete. Names travel
-- with the row so the activity digest never calls Lidarr or Plex.
CREATE TABLE album_confirmations (
    connection_id VARCHAR(64) NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
    release_group TEXT NOT NULL,
    server_id VARCHAR(64) NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
    arr_generation BIGINT NOT NULL,
    server_revision TEXT NOT NULL,
    artist_id TEXT NOT NULL,
    artist_name TEXT NOT NULL,
    title TEXT NOT NULL,
    confirmed_at TEXT NOT NULL,
    observed_tracks INTEGER NOT NULL,
    expected_tracks INTEGER NOT NULL,
    PRIMARY KEY (connection_id, release_group, server_id)
);
