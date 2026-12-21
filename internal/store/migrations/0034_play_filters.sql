-- SPDX-License-Identifier: GPL-2.0-or-later

-- History pages walk these newest first. The trailing short-play columns let the
-- server filter count short plays without reading the wide play rows.
CREATE INDEX watch_plays_server_newest ON watch_plays(server_kind, ended_at DESC, id DESC, media_type, watched_seconds);
CREATE INDEX watch_plays_type_newest ON watch_plays(media_type, ended_at DESC, id DESC);
CREATE INDEX watch_plays_movie_newest ON watch_plays(tmdb_id, ended_at DESC, id DESC) WHERE tmdb_id IS NOT NULL;
CREATE INDEX watch_plays_series_newest ON watch_plays(tvdb_id, ended_at DESC, id DESC) WHERE tvdb_id IS NOT NULL;
-- Counts the short video plays a filter hides.
CREATE INDEX watch_plays_short ON watch_plays(media_type, watched_seconds, server_kind, viewer_id, ended_at);
-- Lets a title search count every match by scanning lowered titles instead of whole play rows.
CREATE INDEX watch_plays_titles ON watch_plays(lower(title), lower(series_title), server_kind, viewer_id, media_type, watched_seconds, ended_at);
-- Every distinct lowered title and series title. A title search matches these few thousand
-- names, then reads their plays through the two lowered-title indexes, instead of testing
-- every play. Names whose plays later change stay; they only cost a lookup that finds nothing.
CREATE TABLE watch_titles(name TEXT PRIMARY KEY);
INSERT INTO watch_titles(name)
SELECT LOWER(title) FROM watch_plays WHERE title IS NOT NULL
UNION
SELECT LOWER(series_title) FROM watch_plays WHERE series_title IS NOT NULL;
CREATE INDEX watch_plays_series_titles ON watch_plays(lower(series_title));
