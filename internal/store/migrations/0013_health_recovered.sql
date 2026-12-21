-- Recovery delivery outlives the active outage and its health classification.
-- A row exists only for an outage whose Down was acknowledged.
CREATE TABLE health_recovered (
    connection_id VARCHAR(64) NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
    outage_id TEXT NOT NULL,
    available_since TEXT NOT NULL,
    PRIMARY KEY (connection_id, outage_id)
);

CREATE INDEX health_recovered_pending ON health_recovered (connection_id, available_since, outage_id);
