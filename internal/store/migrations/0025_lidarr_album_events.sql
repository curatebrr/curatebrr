-- SPDX-License-Identifier: GPL-2.0-or-later

ALTER TABLE album_checks ADD COLUMN attempts INTEGER NOT NULL DEFAULT 0;
ALTER TABLE album_checks ADD COLUMN unavailable_streak INTEGER NOT NULL DEFAULT 0;
UPDATE album_checks SET attempts = reads, reads = CASE WHEN reads > 3 THEN 3 ELSE reads END;
ALTER TABLE album_confirmations ADD COLUMN query_route TEXT NOT NULL DEFAULT '';
ALTER TABLE album_confirmations ADD COLUMN release_id TEXT NOT NULL DEFAULT '';
