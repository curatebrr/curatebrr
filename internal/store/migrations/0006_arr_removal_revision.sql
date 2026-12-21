-- Delete webhooks invalidate older file snapshots without invalidating one another.
ALTER TABLE connections ADD COLUMN arr_removal_revision BIGINT NOT NULL DEFAULT 0;
