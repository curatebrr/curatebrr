-- SPDX-License-Identifier: GPL-2.0-or-later

ALTER TABLE plex_streams ADD COLUMN position_lag_seconds REAL NOT NULL DEFAULT 0;
ALTER TABLE plex_streams ADD COLUMN position_stalled BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE plex_streams ADD COLUMN uncounted_start_seconds REAL NOT NULL DEFAULT 0;
ALTER TABLE plex_streams ADD COLUMN position_interrupted BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE plex_streams ADD COLUMN reclaimable_pause_seconds REAL NOT NULL DEFAULT 0;
