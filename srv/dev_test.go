package srv

import (
	"strings"
	"testing"
)

// The demo must never take over a database with real setup.
func TestDemoRefusesRealDatabase(t *testing.T) {
	path := t.TempDir() + "/real.sqlite3"
	t.Setenv("ALLOW_PLAINTEXT_CREDS", "1")
	s, err := New(Options{DBPath: path, BaseURL: "http://127.0.0.1:1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.setConfig(t.Context(), "admin_password_hash", "x"); err != nil {
		t.Fatal(err)
	}
	s.DB.Close()
	if _, err := New(Options{DBPath: path, BaseURL: "http://127.0.0.1:1", Demo: true}); err == nil || !strings.Contains(err.Error(), "refusing to run the demo") {
		t.Fatalf("demo on a real database: %v", err)
	}
}
