ALTER TABLE connections ADD COLUMN webhook_auth BLOB;

-- Active-source deduplication can be reset without deleting the event log.
CREATE TABLE arr_history_ids (
    connection_id VARCHAR(64) NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
    history_id BIGINT NOT NULL,
    PRIMARY KEY (connection_id, history_id)
);

CREATE TABLE arr_progress (
    connection_id VARCHAR(64) PRIMARY KEY NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
    cursor TEXT NOT NULL,
    backfilled_at TEXT NOT NULL,
    history_count BIGINT NOT NULL,
    title_count BIGINT NOT NULL,
    file_count BIGINT NOT NULL
);

CREATE TABLE arr_titles (
    connection_id VARCHAR(64) NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
    arr_id BIGINT NOT NULL,
    title_key TEXT NOT NULL,
    name TEXT NOT NULL,
    path TEXT NOT NULL,
    external_id TEXT NOT NULL,
    files TEXT NOT NULL,
    removed BOOLEAN NOT NULL,
    PRIMARY KEY (connection_id, arr_id)
);

-- The event log survives removal of the source connection and is kept forever.
CREATE TABLE arr_events (
    connection_id VARCHAR(64) NOT NULL,
    event_key TEXT NOT NULL,
    history_id BIGINT NOT NULL,
    title_id BIGINT NOT NULL,
    title_key TEXT NOT NULL,
    event_type TEXT NOT NULL,
    occurred_at TEXT NOT NULL,
    payload TEXT NOT NULL,
    backfill BOOLEAN NOT NULL,
    PRIMARY KEY (connection_id, event_key)
);

CREATE INDEX arr_events_title ON arr_events (connection_id, title_key, occurred_at);
