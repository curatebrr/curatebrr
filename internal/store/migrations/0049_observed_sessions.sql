-- SPDX-License-Identifier: GPL-2.0-or-later

CREATE TABLE watch_viewers_new (
 id INTEGER PRIMARY KEY,
 server_kind TEXT NOT NULL CHECK(server_kind IN ('plex','silo','jellyfin','emby')),
 server_id TEXT NOT NULL,
 native_id TEXT NOT NULL,
 name TEXT NOT NULL,
 first_seen_at TEXT NOT NULL,
 last_seen_at TEXT NOT NULL,
 person_id INTEGER REFERENCES watch_people(id),
 UNIQUE(server_kind, server_id, native_id)
);
CREATE TABLE watch_plays_new (
 id INTEGER PRIMARY KEY,
 server_kind TEXT NOT NULL CHECK(server_kind IN ('plex','silo','jellyfin','emby')),
 server_id TEXT NOT NULL,
 native_id TEXT NOT NULL,
 source TEXT NOT NULL CHECK(source IN ('silo','recorder','tautulli','jellyfin','emby')),
 viewer_id INTEGER NOT NULL REFERENCES watch_viewers_new(id),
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
 started_unix BIGINT,
 ended_unix BIGINT,
 library_id TEXT,
 library_name TEXT,
 UNIQUE(server_kind, server_id, native_id)
);

INSERT INTO watch_viewers_new (id, server_kind, server_id, native_id, name, first_seen_at, last_seen_at, person_id)
SELECT id, server_kind, server_id, native_id, name, first_seen_at, last_seen_at, person_id FROM watch_viewers;

INSERT INTO watch_plays_new (id, server_kind, server_id, native_id, source, viewer_id, media_type, tmdb_id, tvdb_id, season_number, episode_number, musicbrainz_id, plex_guid, native_item_id, title, series_title, started_at, ended_at, measured, watched_seconds, paused_seconds, duration_seconds, start_position_seconds, end_position_seconds, completed, play_method, player, platform, client_ip, stream_location, started_unix, ended_unix, library_id, library_name)
SELECT id, server_kind, server_id, native_id, source, viewer_id, media_type, tmdb_id, tvdb_id, season_number, episode_number, musicbrainz_id, plex_guid, native_item_id, title, series_title, started_at, ended_at, measured, watched_seconds, paused_seconds, duration_seconds, start_position_seconds, end_position_seconds, completed, play_method, player, platform, client_ip, stream_location, started_unix, ended_unix, library_id, library_name FROM watch_plays;

DROP TABLE watch_plays;
DROP TABLE watch_viewers;
ALTER TABLE watch_viewers_new RENAME TO watch_viewers;
ALTER TABLE watch_plays_new RENAME TO watch_plays;

CREATE INDEX watch_plays_newest ON watch_plays(ended_at DESC, id DESC);
CREATE INDEX watch_plays_viewer_newest ON watch_plays(viewer_id, ended_at DESC, id DESC);
CREATE INDEX watch_plays_movie_completed ON watch_plays(tmdb_id, completed, ended_at DESC, id DESC);
CREATE INDEX watch_plays_series_completed ON watch_plays(tvdb_id, completed, ended_at DESC, id DESC, season_number, episode_number);
CREATE INDEX watch_plays_movie_viewers ON watch_plays(tmdb_id, completed, viewer_id);
CREATE INDEX watch_plays_series_viewers ON watch_plays(tvdb_id, completed, viewer_id, season_number, episode_number);
CREATE INDEX watch_plays_series_episodes ON watch_plays(tvdb_id, completed, season_number, episode_number);
CREATE INDEX watch_plays_recorder ON watch_plays(server_id,viewer_id,native_item_id,started_at,ended_at) WHERE source='recorder';
CREATE INDEX watch_plays_server_newest ON watch_plays(server_kind, ended_at DESC, id DESC, media_type, watched_seconds);
CREATE INDEX watch_plays_type_newest ON watch_plays(media_type, ended_at DESC, id DESC);
CREATE INDEX watch_plays_movie_newest ON watch_plays(tmdb_id, ended_at DESC, id DESC) WHERE tmdb_id IS NOT NULL;
CREATE INDEX watch_plays_series_newest ON watch_plays(tvdb_id, ended_at DESC, id DESC) WHERE tvdb_id IS NOT NULL;
CREATE INDEX watch_plays_short ON watch_plays(media_type, watched_seconds, server_kind, viewer_id, ended_at);
CREATE INDEX watch_plays_titles ON watch_plays(lower(title), lower(series_title), server_kind, viewer_id, media_type, watched_seconds, ended_at);
CREATE INDEX watch_plays_series_titles ON watch_plays(lower(series_title));
CREATE INDEX watch_plays_track_artist ON watch_plays(lower(series_title), ended_at DESC, id DESC) WHERE media_type='track';
CREATE INDEX watch_plays_ended_unix ON watch_plays(ended_unix);
CREATE INDEX watch_viewers_person ON watch_viewers(person_id) WHERE person_id IS NOT NULL;
CREATE INDEX watch_plays_stats_groups ON watch_plays(
 media_type, server_kind, viewer_id, play_method, platform, server_id, library_id, library_name,
 (CASE WHEN media_type = 'movie' THEN tmdb_id WHEN media_type = 'episode' THEN tvdb_id END),
 series_title, (CASE WHEN media_type = 'track' OR (media_type = 'episode' AND series_title IS NOT NULL) THEN NULL ELSE title END),
 ended_unix, started_unix, watched_seconds, tmdb_id, tvdb_id, title
);
CREATE INDEX watch_plays_missing_library ON watch_plays(server_kind, server_id) WHERE library_id IS NULL;

CREATE TABLE watch_devices (
 viewer_id INTEGER NOT NULL REFERENCES watch_viewers(id),
 device_id TEXT NOT NULL,
 play_id INTEGER NOT NULL REFERENCES watch_plays(id),
 PRIMARY KEY(viewer_id, device_id)
);
