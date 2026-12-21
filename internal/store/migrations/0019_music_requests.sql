CREATE TABLE music_requests (
    id VARCHAR(64) PRIMARY KEY NOT NULL,
    owner_id VARCHAR(64) NOT NULL REFERENCES users(id),
    connection_id VARCHAR(64) NOT NULL,
    arr_generation BIGINT NOT NULL,
    target_id VARCHAR(128) NOT NULL,
    artist_mbid VARCHAR(36) NOT NULL,
    release_group_id VARCHAR(36) NOT NULL,
    quality_profile_id INTEGER NOT NULL,
    root_folder_path TEXT NOT NULL,
    artist TEXT NOT NULL,
    album TEXT NOT NULL,
    state VARCHAR(32) NOT NULL,
    action VARCHAR(32) NOT NULL,
    problem TEXT NOT NULL,
    created_at TIMESTAMP NOT NULL,
    updated_at TIMESTAMP NOT NULL,
    UNIQUE (owner_id, connection_id, arr_generation, target_id)
);
