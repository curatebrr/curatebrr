-- SPDX-License-Identifier: GPL-2.0-or-later

-- A Silo sign-in link proves one Silo profile through Quick Connect. It is kept
-- apart from the Silo account link, which covers viewers and signs nobody in.
CREATE TABLE linked_accounts_new (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id VARCHAR(64) NOT NULL REFERENCES users(id),
    server_kind TEXT NOT NULL CHECK(server_kind IN ('plex','silo','silo-profile','jellyfin','emby')),
    server_id TEXT NOT NULL,
    account_id TEXT NOT NULL,
    name TEXT NOT NULL,
    created_at TEXT NOT NULL,
    UNIQUE(user_id, server_kind, server_id),
    UNIQUE(server_kind, server_id, account_id)
);

CREATE TABLE linked_viewers_new (
    account_id INTEGER NOT NULL REFERENCES linked_accounts_new(id),
    server_kind TEXT NOT NULL CHECK(server_kind IN ('plex','silo','jellyfin','emby')),
    server_id TEXT NOT NULL,
    native_id TEXT NOT NULL,
    server_name TEXT NOT NULL,
    name TEXT NOT NULL,
    PRIMARY KEY(server_kind, server_id, native_id)
);

INSERT INTO linked_accounts_new (id, user_id, server_kind, server_id, account_id, name, created_at)
SELECT id, user_id, server_kind, server_id, account_id, name, created_at FROM linked_accounts;

-- Keep the high water mark of unlinked accounts, as 0048 does.
UPDATE sqlite_sequence
SET seq = (SELECT MAX(seq) FROM sqlite_sequence WHERE name IN ('linked_accounts', 'linked_accounts_new'))
WHERE name = 'linked_accounts_new';

INSERT INTO linked_viewers_new (account_id, server_kind, server_id, native_id, server_name, name)
SELECT account_id, server_kind, server_id, native_id, server_name, name FROM linked_viewers;

DROP TABLE linked_viewers;
DROP TABLE linked_accounts;
ALTER TABLE linked_accounts_new RENAME TO linked_accounts;
ALTER TABLE linked_viewers_new RENAME TO linked_viewers;

CREATE UNIQUE INDEX linked_accounts_single_provider ON linked_accounts (user_id, server_kind)
WHERE server_kind IN ('plex', 'silo');
