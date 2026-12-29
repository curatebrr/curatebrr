-- SPDX-License-Identifier: GPL-2.0-or-later

-- Name the Lidarr events each media server is still owed, so a recheck asks
-- about those albums only. Older rows keep the default, which means unknown.
-- A hold's empty default differs from '{}', which records that it owes none.
ALTER TABLE refresh_pending ADD COLUMN destination_albums TEXT NOT NULL DEFAULT '{}';
ALTER TABLE refresh_held ADD COLUMN music_albums TEXT NOT NULL DEFAULT '';
