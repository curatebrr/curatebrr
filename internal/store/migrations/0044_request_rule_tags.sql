-- SPDX-License-Identifier: GPL-2.0-or-later

ALTER TABLE request_rules ADD COLUMN tags TEXT NOT NULL DEFAULT '[]';
ALTER TABLE music_requests ADD COLUMN pending_tags TEXT NOT NULL DEFAULT '[]';
