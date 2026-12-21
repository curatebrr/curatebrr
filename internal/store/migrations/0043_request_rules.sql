-- SPDX-License-Identifier: GPL-2.0-or-later

CREATE TABLE request_rules (
 position INTEGER PRIMARY KEY,
 name TEXT NOT NULL,
 choice TEXT NOT NULL,
 kind TEXT NOT NULL CHECK (kind IN ('movie', 'tv', 'music')),
 original_language TEXT NOT NULL,
 anime BOOLEAN,
 connection_id TEXT NOT NULL,
 arr_generation BIGINT NOT NULL,
 quality_profile_id INTEGER NOT NULL,
 root_folder_path TEXT NOT NULL
);
