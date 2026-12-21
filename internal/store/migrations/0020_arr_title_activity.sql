ALTER TABLE arr_titles ADD COLUMN activity_metadata TEXT NOT NULL DEFAULT '{}';
CREATE INDEX refresh_confirmations_title ON refresh_confirmations (connection_id, title_id);
