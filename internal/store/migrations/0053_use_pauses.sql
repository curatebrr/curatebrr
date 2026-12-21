-- SPDX-License-Identifier: GPL-2.0-or-later

CREATE TABLE use_pauses (
    connection_id TEXT NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
    group_name VARCHAR(16) NOT NULL REFERENCES feature_groups(name),
    revision BIGINT NOT NULL,
    paused_at TEXT NOT NULL,
    resumed_at TEXT,
    PRIMARY KEY(connection_id, group_name, revision)
);
