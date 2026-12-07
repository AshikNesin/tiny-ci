-- backends.updated_at was added to the UpdateBackend query without a schema
-- change; existing databases lack the column, so UPDATEs failed with
-- "no such column". Fresh databases get the column from this migration too.
ALTER TABLE backends ADD COLUMN updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP;
