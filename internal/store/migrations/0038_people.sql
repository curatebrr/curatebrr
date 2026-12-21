-- SPDX-License-Identifier: GPL-2.0-or-later

-- A person is viewers the owner joined across media servers. Only the owner joins them;
-- separating a person clears its viewers' person and deletes it. Plays are never touched.
-- AUTOINCREMENT never hands a separated person's id to a later one, so a stale person filter
-- or a repeated separation cannot reach someone new. Postgres writes it as an identity column,
-- as autobrr/qui maps it.
CREATE TABLE watch_people (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 name TEXT NOT NULL,
 created_at TEXT NOT NULL
);
ALTER TABLE watch_viewers ADD COLUMN person_id INTEGER REFERENCES watch_people(id);
CREATE INDEX watch_viewers_person ON watch_viewers(person_id) WHERE person_id IS NOT NULL;
