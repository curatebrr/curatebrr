ALTER TABLE connections ADD COLUMN credential_revision TEXT NOT NULL DEFAULT '';
UPDATE connections SET credential_revision = revision;

ALTER TABLE library_compare_attempts RENAME COLUMN server_revision TO credential_revision;
