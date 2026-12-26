package db

import (
	"database/sql"
	"embed"
	"fmt"

	"github.com/ashiknesin/tiny-ci/groot/core/sqlitedb"
)

//go:generate go tool github.com/sqlc-dev/sqlc/cmd/sqlc generate

//go:embed migrations/*.sql
var migrationFS embed.FS

// Open opens an sqlite database with groot's pragmas (groot/core/sqlitedb):
// foreign_keys (the ON DELETE CASCADE behind repo deletion), WAL and a
// busy timeout, applied per pooled connection through the DSN.
func Open(path string) (*sql.DB, error) {
	return sqlitedb.Open(path)
}

// migrations are tiny-ci's NNN-*.sql files, recorded in the "migrations"
// table that 001-base.sql creates.
var migrations = sqlitedb.Migrations{
	FS:                migrationFS,
	Dir:               "migrations",
	AppliedUnrecorded: appliedUnrecorded,
	Table:             "migrations",
}

// RunMigrations executes database migrations in numeric order (NNN-*.sql).
func RunMigrations(db *sql.DB) error {
	if _, err := sqlitedb.Migrate(db, migrations); err != nil {
		return fmt.Errorf("run migrations: %w", err)
	}
	return nil
}

// appliedUnrecorded detects migrations that ran on an existing database
// without recording themselves (before the runner recorded every
// migration): re-running them would fail.
var appliedUnrecorded = map[int]func(*sql.DB) bool{
	3: func(db *sql.DB) bool { return columnExists(db, "backends", "updated_at") },
	5: func(db *sql.DB) bool { return columnExists(db, "repos", "fork_seen_at") },
	6: func(db *sql.DB) bool { return columnExists(db, "repos", "allow_sessions") },
	7: func(db *sql.DB) bool { return columnExists(db, "routes", "strategy") },
	8: func(db *sql.DB) bool { return columnExists(db, "repos", "allow_sshgift") },
}

func columnExists(db *sql.DB, table, column string) bool {
	var n int
	err := db.QueryRow("SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?", table, column).Scan(&n)
	return err == nil && n > 0
}
