-- SPDX-License-Identifier: GPL-2.0-or-later

CREATE TABLE watch_viewers (
 id INTEGER PRIMARY KEY,
 server_kind TEXT NOT NULL CHECK(server_kind IN ('plex','silo')),
 server_id TEXT NOT NULL,
 native_id TEXT NOT NULL,
 name TEXT NOT NULL,
 first_seen_at TEXT NOT NULL,
 last_seen_at TEXT NOT NULL,
 UNIQUE(server_kind, server_id, native_id)
);
CREATE TABLE watch_plays (
 id INTEGER PRIMARY KEY,
 server_kind TEXT NOT NULL CHECK(server_kind IN ('plex','silo')),
 server_id TEXT NOT NULL,
 native_id TEXT NOT NULL,
 source TEXT NOT NULL CHECK(source IN ('silo','recorder','tautulli')),
 viewer_id INTEGER NOT NULL REFERENCES watch_viewers(id),
 media_type TEXT CHECK(media_type IN ('movie','episode','track','other')),
 tmdb_id INTEGER,
 tvdb_id INTEGER,
 season_number INTEGER,
 episode_number INTEGER,
 musicbrainz_id TEXT,
 plex_guid TEXT,
 native_item_id TEXT,
 title TEXT,
 series_title TEXT,
 started_at TEXT NOT NULL,
 ended_at TEXT NOT NULL,
 measured BOOLEAN,
 watched_seconds REAL,
 paused_seconds REAL,
 duration_seconds REAL,
 start_position_seconds REAL,
 end_position_seconds REAL,
 completed BOOLEAN,
 play_method TEXT CHECK(play_method IN ('direct_play','direct_stream','transcode')),
 player TEXT,
 platform TEXT,
 client_ip TEXT,
 stream_location TEXT CHECK(stream_location IN ('local','remote')),
 UNIQUE(server_kind, server_id, native_id)
);
CREATE INDEX watch_plays_newest ON watch_plays(ended_at DESC, id DESC);
CREATE INDEX watch_plays_viewer_newest ON watch_plays(viewer_id, ended_at DESC, id DESC);
CREATE TABLE watch_sync (
 connection_id TEXT PRIMARY KEY REFERENCES connections(id) ON DELETE CASCADE,
 server_id TEXT,
 cursor TEXT,
 backfilled_at TEXT,
 last_status TEXT NOT NULL,
 last_error TEXT,
 updated_at TEXT NOT NULL
);
