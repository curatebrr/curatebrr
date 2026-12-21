-- SPDX-License-Identifier: GPL-2.0-or-later

-- Track plays carry the artist only as its name, so an artist page reads its
-- track plays through this index instead of scanning every play.
CREATE INDEX watch_plays_track_artist ON watch_plays(lower(series_title), ended_at DESC, id DESC) WHERE media_type='track';
