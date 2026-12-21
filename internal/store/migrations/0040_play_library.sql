-- SPDX-License-Identifier: GPL-2.0-or-later

ALTER TABLE watch_plays ADD COLUMN library_id TEXT;
ALTER TABLE watch_plays ADD COLUMN library_name TEXT;
ALTER TABLE plex_streams ADD COLUMN library_id TEXT;
ALTER TABLE plex_streams ADD COLUMN library_name TEXT;
