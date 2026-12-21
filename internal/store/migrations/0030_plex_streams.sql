-- SPDX-License-Identifier: GPL-2.0-or-later

CREATE TABLE plex_streams (
 connection_id TEXT NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
 server_id TEXT NOT NULL,
 session_id TEXT NOT NULL,
 session_key TEXT NOT NULL,
 rating_key TEXT NOT NULL,
 viewer_native_id TEXT NOT NULL,
 viewer_name TEXT NOT NULL,
 media_type TEXT,
 tmdb_id INTEGER,
 tvdb_id INTEGER,
 season_number INTEGER,
 episode_number INTEGER,
 musicbrainz_id TEXT,
 plex_guid TEXT,
 native_item_id TEXT,
 title TEXT,
 series_title TEXT,
 player TEXT,
 platform TEXT,
 client_ip TEXT,
 stream_location TEXT,
 play_method TEXT,
 duration_seconds REAL,
 start_position_seconds REAL,
 started_at TEXT NOT NULL,
 last_seen_at TEXT NOT NULL,
 last_state TEXT NOT NULL,
 last_position REAL,
 watched_seconds REAL,
 paused_seconds REAL,
 missed_polls INTEGER NOT NULL DEFAULT 0,
 first_missing_at TEXT,
 PRIMARY KEY(connection_id, server_id, session_key)
);

ALTER TABLE watch_sync ADD COLUMN server_revision TEXT;
ALTER TABLE watch_sync ADD COLUMN credential_revision TEXT;
