-- SPDX-License-Identifier: GPL-2.0-or-later

CREATE TABLE watch_people (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 name TEXT NOT NULL,
 created_at TEXT NOT NULL
);
ALTER TABLE watch_viewers ADD COLUMN person_id INTEGER REFERENCES watch_people(id);
CREATE INDEX watch_viewers_person ON watch_viewers(person_id) WHERE person_id IS NOT NULL;
