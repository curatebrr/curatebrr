-- SPDX-License-Identifier: GPL-2.0-or-later

-- Lidarr album and artist identities, so an album's events are an index lookup
-- instead of a JSON filter over the connection's whole event log.
ALTER TABLE arr_events ADD COLUMN lidarr_album TEXT GENERATED ALWAYS AS (CASE WHEN event_type IN ('Download', 'AlbumDelete') AND json_valid(payload)
 THEN NULLIF(lower(trim(json_extract(payload, '$.album.mbId'), char(9, 10, 11, 12, 13, 32))), '') END) VIRTUAL;
ALTER TABLE arr_events ADD COLUMN lidarr_artist TEXT GENERATED ALWAYS AS (CASE WHEN event_type = 'ArtistDelete' AND json_valid(payload)
 THEN NULLIF(lower(trim(json_extract(payload, '$.artist.mbId'), char(9, 10, 11, 12, 13, 32))), '') END) VIRTUAL;
CREATE INDEX arr_events_lidarr_album ON arr_events (connection_id, lidarr_album) WHERE lidarr_album IS NOT NULL;
CREATE INDEX arr_events_lidarr_artist ON arr_events (connection_id, lidarr_artist) WHERE lidarr_artist IS NOT NULL;
CREATE INDEX album_checks_owed ON album_checks (retired, due_at, server_id, connection_id, release_group);
CREATE INDEX album_confirmations_confirmed ON album_confirmations (confirmed_at);
