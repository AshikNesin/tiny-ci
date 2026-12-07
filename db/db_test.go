package db

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/ashiknesin/tiny-ci/db/dbgen"
)

// TestMigrationsOnExistingData upgrades a database that already holds rows
// from the schema before each later migration. A fresh, empty database
// accepts statements a populated one rejects (ADD COLUMN with a
// non-constant default), so the fresh-database tests cannot catch those.
func TestMigrationsOnExistingData(t *testing.T) {
	conn, err := Open(filepath.Join(t.TempDir(), "test.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	for _, m := range []string{"001-base.sql", "002-jobs.sql"} {
		if err := executeMigration(conn, m); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := conn.Exec(`INSERT INTO backends (kind, name, slots, arch, spend_cap_cents)
		VALUES ('agent', 'mac', 2, 'arm64', 0)`); err != nil {
		t.Fatal(err)
	}

	// Twice: a migration that does not record itself runs again on the
	// next start and fails there.
	for i := 0; i < 2; i++ {
		if err := RunMigrations(conn); err != nil {
			t.Fatalf("RunMigrations (run %d): %v", i+1, err)
		}
	}

	ctx := context.Background()
	q := dbgen.New(conn)
	old, err := q.GetBackendByName(ctx, "mac")
	if err != nil {
		t.Fatal(err)
	}
	if !old.UpdatedAt.Equal(old.CreatedAt) {
		t.Errorf("existing row: updated_at = %v, want created_at %v", old.UpdatedAt, old.CreatedAt)
	}
	if err := q.UpdateBackend(ctx, dbgen.UpdateBackendParams{
		Name: "mac", Enabled: 1, Slots: 3, Arch: "arm64", ID: old.ID,
	}); err != nil {
		t.Fatalf("UpdateBackend: %v", err)
	}
	if _, err := q.CreateBackend(ctx, dbgen.CreateBackendParams{
		Kind: "agent", Name: "mac-2", Slots: 2, Arch: "arm64",
	}); err != nil {
		t.Fatal(err)
	}
	created, err := q.GetBackendByName(ctx, "mac-2")
	if err != nil {
		t.Fatal(err)
	}
	if created.UpdatedAt.Year() < 2000 {
		t.Errorf("new row: updated_at = %v, want the insert time", created.UpdatedAt)
	}
}
