-- SPDX-License-Identifier: GPL-2.0-or-later

CREATE TABLE use_pauses (
    connection_id TEXT NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
    group_name VARCHAR(16) NOT NULL REFERENCES feature_groups(name),
    revision BIGINT NOT NULL,
    paused_at TEXT NOT NULL,
    resumed_at TEXT,
    PRIMARY KEY(connection_id, group_name, revision)
);

ALTER TABLE refresh_pending ADD COLUMN occurred_at TEXT;
ALTER TABLE refresh_pending ADD COLUMN retained_servers TEXT NOT NULL DEFAULT '[]';

CREATE TABLE paused_targets (
    server_id VARCHAR(64) NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
    connection_id VARCHAR(64) NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
    folder TEXT NOT NULL,
    title_id BIGINT NOT NULL,
    files TEXT NOT NULL,
    revision TEXT NOT NULL,
    sent BOOLEAN NOT NULL,
    PRIMARY KEY(server_id, connection_id, folder, title_id)
);
ALTER TABLE arr_progress ADD COLUMN inventory_due BOOLEAN NOT NULL DEFAULT FALSE;
