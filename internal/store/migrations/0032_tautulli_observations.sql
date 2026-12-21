-- SPDX-License-Identifier: GPL-2.0-or-later
CREATE TABLE tautulli_import_rows (
 connection_id TEXT NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
 run_id TEXT NOT NULL,
 row_key TEXT NOT NULL,
 PRIMARY KEY(connection_id,run_id,row_key)
);
