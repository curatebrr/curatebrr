-- SPDX-License-Identifier: GPL-2.0-or-later

ALTER TABLE users ADD COLUMN requester_enabled BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE users ADD COLUMN request_movies BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE users ADD COLUMN request_tv BOOLEAN NOT NULL DEFAULT FALSE;

CREATE TABLE request_approvals (
    id VARCHAR(64) PRIMARY KEY NOT NULL,
    requester_id VARCHAR(64) NOT NULL REFERENCES users(id),
    kind VARCHAR(8) NOT NULL CHECK (kind IN ('movie','tv')),
    external_id BIGINT NOT NULL,
    scope TEXT NOT NULL,
    edits TEXT NOT NULL,
    destination TEXT NOT NULL,
    state VARCHAR(16) NOT NULL CHECK (state IN ('pending','approving','reconfirm','approved','declined','superseded')),
    revision BIGINT NOT NULL,
    decided_by VARCHAR(64) REFERENCES users(id),
    reason TEXT NOT NULL,
    request_id VARCHAR(64) NOT NULL,
    created_at TIMESTAMP NOT NULL,
    updated_at TIMESTAMP NOT NULL
);
CREATE INDEX request_approvals_history ON request_approvals(requester_id, created_at, id);
CREATE INDEX request_approvals_queue ON request_approvals(state, created_at, id);

CREATE TABLE approval_actions (
    connection_id VARCHAR(64) NOT NULL,
    arr_generation BIGINT NOT NULL,
    kind VARCHAR(8) NOT NULL,
    external_id BIGINT NOT NULL,
    action TEXT NOT NULL,
    approval_id VARCHAR(64) NOT NULL REFERENCES request_approvals(id),
    add_seasons TEXT NOT NULL DEFAULT '[]',
    previous_add_seasons TEXT,
    previous_add_id VARCHAR(64) REFERENCES request_approvals(id),
    completed BOOLEAN NOT NULL DEFAULT FALSE,
    PRIMARY KEY (connection_id, arr_generation, kind, external_id, action)
);
