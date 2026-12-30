-- SPDX-License-Identifier: GPL-2.0-or-later

-- Name each arr and selected library whose list had no files in a comparison.
-- library_id is empty for an arr. listed_before separates a list that lost its
-- files from one never in use. While files are still expected in it, its last
-- results are kept and the owner is told. answered_at dates those results and is
-- empty without any. A row only describes the comparison with the same
-- completed_at, so rows an older version leaves behind are ignored.
CREATE TABLE library_compare_gaps (
    server_id VARCHAR(64) NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
    connection_id VARCHAR(64) NOT NULL,
    library_id TEXT NOT NULL,
    completed_at TEXT NOT NULL,
    listed_before BOOLEAN NOT NULL,
    expected BOOLEAN NOT NULL,
    answered_at TEXT NOT NULL,
    PRIMARY KEY (server_id, connection_id, library_id)
);
