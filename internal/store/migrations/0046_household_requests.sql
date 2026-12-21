-- SPDX-License-Identifier: GPL-2.0-or-later

ALTER TABLE users ADD COLUMN auto_movies BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE users ADD COLUMN auto_tv BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE users ADD COLUMN requester_epoch BIGINT NOT NULL DEFAULT 0;
ALTER TABLE users ADD COLUMN permission_revision BIGINT NOT NULL DEFAULT 0;
ALTER TABLE request_approvals ADD COLUMN automatic BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE request_approvals ADD COLUMN submission_id TEXT;
CREATE UNIQUE INDEX request_approvals_submission ON request_approvals(requester_id, submission_id);
CREATE TABLE household_sources (
    kind VARCHAR(8) PRIMARY KEY NOT NULL CHECK (kind IN ('movie','tv')),
    connection_id VARCHAR(64) NOT NULL,
    arr_generation BIGINT NOT NULL
);

CREATE INDEX request_approvals_title ON request_approvals(requester_id, kind, external_id);
CREATE TABLE household_submission_aliases (
    requester_id VARCHAR(64) NOT NULL REFERENCES users(id),
    submission_id TEXT NOT NULL,
    approval_id VARCHAR(64) NOT NULL REFERENCES request_approvals(id),
    all_seasons BOOLEAN NOT NULL,
    seasons TEXT NOT NULL,
    PRIMARY KEY (requester_id, submission_id)
);
