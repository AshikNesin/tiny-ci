package db

import (
	"testing"
)

// Reopening a database must not re-run migrations (every restart does it).
func TestRunMigrationsTwice(t *testing.T) {
	path := t.TempDir() + "/t.sqlite3"
	for i := 0; i < 2; i++ {
		db, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := RunMigrations(db); err != nil {
			t.Fatalf("run %d: %v", i+1, err)
		}
		db.Close()
	}
}

// A database where 003 ran but was never recorded (the bug this runner
// fixes) opens cleanly and gets 003 recorded.
func TestRunMigrationsRecordsUnrecorded003(t *testing.T) {
	path := t.TempDir() + "/t.sqlite3"
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := RunMigrations(db); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("DELETE FROM migrations WHERE migration_number >= 3"); err != nil {
		t.Fatal(err)
	}
	if err := RunMigrations(db); err != nil {
		t.Fatalf("reopen with unrecorded 003: %v", err)
	}
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM migrations WHERE migration_number = 3").Scan(&n); err != nil || n != 1 {
		t.Fatalf("003 not recorded: %d %v", n, err)
	}
}
