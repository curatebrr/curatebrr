-- SPDX-License-Identifier: GPL-2.0-or-later

CREATE TABLE connection_accounts (
 connection_id TEXT PRIMARY KEY REFERENCES connections(id) ON DELETE CASCADE,
 name TEXT NOT NULL,
 administrator BOOLEAN NOT NULL,
 every_profile BOOLEAN NOT NULL
);
