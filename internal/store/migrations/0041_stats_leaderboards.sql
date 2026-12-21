-- SPDX-License-Identifier: GPL-2.0-or-later

DROP INDEX watch_plays_stats_groups;
CREATE INDEX watch_plays_stats_groups ON watch_plays(
 media_type, server_kind, viewer_id, play_method, platform, server_id, library_id, library_name,
 (CASE WHEN media_type = 'movie' THEN tmdb_id WHEN media_type = 'episode' THEN tvdb_id END),
 series_title, (CASE WHEN media_type = 'track' OR (media_type = 'episode' AND series_title IS NOT NULL) THEN NULL ELSE title END),
 ended_unix, started_unix, watched_seconds, tmdb_id, tvdb_id, title
);
