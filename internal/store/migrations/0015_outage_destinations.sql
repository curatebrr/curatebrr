-- Delivery belongs to a saved Discord endpoint, independently of its peers.
CREATE TABLE health_outage_deliveries (
    connection_id VARCHAR(64) NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
    outage_id TEXT NOT NULL,
    destination_id VARCHAR(64) NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
    destination_revision TEXT NOT NULL,
    down_delivered BOOLEAN NOT NULL DEFAULT FALSE,
    recovered BOOLEAN NOT NULL DEFAULT FALSE,
    available_since TEXT NOT NULL DEFAULT '',
    retry_delay BIGINT NOT NULL DEFAULT 0,
    retry_at TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (connection_id, outage_id, destination_id)
);

-- The old global receipt was true only after every saved destination succeeded.
INSERT INTO health_outage_deliveries
    (connection_id, outage_id, destination_id, destination_revision, down_delivered)
SELECT h.connection_id, h.outage_id, c.id, c.revision, TRUE
FROM server_health h CROSS JOIN connections c
WHERE h.outage_id <> '' AND h.down_emitted = TRUE AND c.kind = 'discord';

INSERT INTO health_outage_deliveries
    (connection_id, outage_id, destination_id, destination_revision, down_delivered, recovered, available_since)
SELECT h.connection_id, h.outage_id, c.id, c.revision, TRUE, TRUE, h.available_since
FROM health_recovered h CROSS JOIN connections c WHERE c.kind = 'discord';

DROP TABLE health_recovered;

CREATE INDEX health_outage_pending ON health_outage_deliveries (connection_id, recovered, available_since, outage_id);
