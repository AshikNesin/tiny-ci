-- backends.updated_at was added to the UpdateBackend query without a schema
-- change; existing databases lack the column, so UPDATEs failed with
-- "no such column".
--
-- SQLite refuses ADD COLUMN with a non-constant default (CURRENT_TIMESTAMP)
-- on a table that already has rows, so the column gets a constant default,
-- existing rows are backfilled from created_at, and CreateBackend sets the
-- value on insert.
ALTER TABLE backends ADD COLUMN updated_at TIMESTAMP NOT NULL DEFAULT '1970-01-01 00:00:00';

UPDATE backends SET updated_at = created_at;

INSERT
OR IGNORE INTO migrations (migration_number, migration_name)
VALUES
    (003, '003-backends-updated-at');
