-- SPDX-License-Identifier: GPL-2.0-or-later

CREATE INDEX watch_plays_missing_library ON watch_plays(server_kind, server_id) WHERE library_id IS NULL;

CREATE TABLE watch_libraries (
 server_kind TEXT NOT NULL,
 server_id TEXT NOT NULL,
 library_id TEXT NOT NULL,
 name TEXT NOT NULL,
 PRIMARY KEY (server_kind, server_id, library_id)
);
