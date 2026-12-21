-- SPDX-License-Identifier: GPL-2.0-or-later

-- Each play's start and end as UTC Unix seconds. Watch stats filter, bucket and sweep plays
-- by time; integers are compact in an index and need no parsing. SQL has no portable way to
-- read the stored text times, so store.Open sets these in Go to match them on every start:
-- all plays on the first start after this migration, then any an older binary wrote or changed.
ALTER TABLE watch_plays ADD COLUMN started_unix BIGINT;
ALTER TABLE watch_plays ADD COLUMN ended_unix BIGINT;

-- Finds a play by its end: the newest play of a top title and the last play before an empty period.
CREATE INDEX watch_plays_ended_unix ON watch_plays(ended_unix);

-- Watch stats read every play in the period in one pass over this index, grouped by media
-- type, media server, viewer, play method, platform and title, in index order instead of
-- sorting every play. The title is a movie, a series or an artist, else the lowered name;
-- internal/store/watch_stats.go repeats the expression exactly, so SQLite reads it from here.
-- SQLite counts an expression index as covering only when it also holds the columns the expression reads.
CREATE INDEX watch_plays_stats_groups ON watch_plays(media_type, server_kind, viewer_id, play_method, platform, (CASE
 WHEN media_type = 'movie' AND tmdb_id IS NOT NULL THEN 'movie:' || CAST(tmdb_id AS TEXT)
 WHEN media_type = 'episode' AND tvdb_id IS NOT NULL THEN 'series:' || CAST(tvdb_id AS TEXT)
 WHEN media_type = 'track' THEN 'artist:' || LOWER(COALESCE(series_title, ''))
 WHEN media_type = 'episode' THEN 'episode:' || LOWER(COALESCE(series_title, title, ''))
 ELSE COALESCE(media_type, 'unknown') || ':' || LOWER(COALESCE(title, ''))
END), ended_unix, started_unix, watched_seconds, tmdb_id, tvdb_id, title, series_title);
