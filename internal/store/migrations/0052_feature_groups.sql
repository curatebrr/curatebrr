-- SPDX-License-Identifier: GPL-2.0-or-later

CREATE TABLE install_origin (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
    origin VARCHAR(8) NOT NULL CHECK (origin IN ('fresh', 'existing'))
);

CREATE TABLE feature_groups (
    name VARCHAR(16) PRIMARY KEY NOT NULL CHECK (name IN ('requests', 'playback', 'refreshes')),
    enabled BOOLEAN NOT NULL,
    revision BIGINT NOT NULL CHECK (revision > 0)
);

CREATE TABLE group_options (
    group_name VARCHAR(16) NOT NULL REFERENCES feature_groups(name),
    name VARCHAR(32) NOT NULL,
    enabled BOOLEAN NOT NULL,
    PRIMARY KEY (group_name, name)
);

CREATE TABLE outside_sources (
    name VARCHAR(32) PRIMARY KEY NOT NULL,
    enabled BOOLEAN NOT NULL
);

ALTER TABLE connections ADD COLUMN use_requests BOOLEAN NOT NULL DEFAULT TRUE;
ALTER TABLE connections ADD COLUMN use_playback BOOLEAN NOT NULL DEFAULT TRUE;
ALTER TABLE connections ADD COLUMN use_refreshes BOOLEAN NOT NULL DEFAULT TRUE;
ALTER TABLE connections ADD COLUMN use_recently_added BOOLEAN NOT NULL DEFAULT TRUE;
ALTER TABLE connections ADD COLUMN paused BOOLEAN NOT NULL DEFAULT FALSE;
