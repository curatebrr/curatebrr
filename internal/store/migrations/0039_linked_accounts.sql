-- SPDX-License-Identifier: GPL-2.0-or-later

-- A signed-in user links their own Plex account and Silo profiles by signing in to each.
-- A link keeps only what identifies the account, never a token. Each link names the viewers
-- it covers, so a viewer recorded later joins the user's person when it first appears.
-- The user's person holds those viewers; plays are never touched.
ALTER TABLE watch_people ADD COLUMN user_id VARCHAR(64) REFERENCES users(id);
CREATE UNIQUE INDEX watch_people_user ON watch_people(user_id);
CREATE TABLE linked_accounts (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 user_id VARCHAR(64) NOT NULL REFERENCES users(id),
 server_kind TEXT NOT NULL CHECK(server_kind IN ('plex','silo')),
 server_id TEXT NOT NULL,
 account_id TEXT NOT NULL,
 name TEXT NOT NULL,
 created_at TEXT NOT NULL,
 UNIQUE(user_id, server_kind),
 UNIQUE(server_kind, server_id, account_id)
);
CREATE TABLE linked_viewers (
 account_id INTEGER NOT NULL REFERENCES linked_accounts(id),
 server_kind TEXT NOT NULL CHECK(server_kind IN ('plex','silo')),
 server_id TEXT NOT NULL,
 native_id TEXT NOT NULL,
 server_name TEXT NOT NULL,
 name TEXT NOT NULL,
 PRIMARY KEY(server_kind, server_id, native_id)
);
