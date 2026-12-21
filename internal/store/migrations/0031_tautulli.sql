-- SPDX-License-Identifier: GPL-2.0-or-later
CREATE TABLE tautulli_imports (
 connection_id TEXT PRIMARY KEY REFERENCES connections(id) ON DELETE CASCADE,
 progress TEXT NOT NULL
);
CREATE INDEX watch_plays_recorder ON watch_plays(server_id,viewer_id,native_item_id,started_at,ended_at) WHERE source='recorder';
