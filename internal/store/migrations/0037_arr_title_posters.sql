-- SPDX-License-Identifier: GPL-2.0-or-later

-- Each arr title's poster, as the remote TMDB or TVDB image URL from the library reads the arr
-- poller and the compare already make. NULL when the arr offered none. Never an arr's own
-- MediaCover path, which needs the arr's API key to read.
ALTER TABLE arr_titles ADD COLUMN poster_url TEXT;

-- Finds a played or streaming title's poster by its TMDB or TVDB identity.
CREATE INDEX arr_titles_external_id ON arr_titles(external_id);
