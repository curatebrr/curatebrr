-- Fence in-flight polls when a connection changes source, including A-to-B-to-A.
ALTER TABLE connections ADD COLUMN arr_generation BIGINT NOT NULL DEFAULT 0;
