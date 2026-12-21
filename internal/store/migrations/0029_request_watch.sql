-- SPDX-License-Identifier: GPL-2.0-or-later

CREATE INDEX watch_plays_movie_completed ON watch_plays(tmdb_id, completed, ended_at DESC, id DESC);
CREATE INDEX watch_plays_series_completed ON watch_plays(tvdb_id, completed, ended_at DESC, id DESC, season_number, episode_number);
CREATE INDEX watch_plays_movie_viewers ON watch_plays(tmdb_id, completed, viewer_id);
CREATE INDEX watch_plays_series_viewers ON watch_plays(tvdb_id, completed, viewer_id, season_number, episode_number);
CREATE INDEX watch_plays_series_episodes ON watch_plays(tvdb_id, completed, season_number, episode_number);
