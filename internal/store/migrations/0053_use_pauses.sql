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
ALTER TABLE refresh_targets ADD COLUMN paused_files TEXT;
ALTER TABLE arr_progress ADD COLUMN inventory_due BOOLEAN NOT NULL DEFAULT FALSE;
