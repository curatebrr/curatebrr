CREATE TABLE application_secrets (
    name TEXT PRIMARY KEY,
    value BLOB NOT NULL
);
ALTER TABLE library_files ADD COLUMN identities TEXT NOT NULL DEFAULT '[]';
ALTER TABLE library_files ADD COLUMN series BOOLEAN NOT NULL DEFAULT FALSE;
