package srv

import (
	"testing"

	"github.com/ashiknesin/tiny-ci/backend"
	"github.com/ashiknesin/tiny-ci/backend/fake"
	"github.com/ashiknesin/tiny-ci/db/dbgen"
)

func TestBackendRegistrySync(t *testing.T) {
	builds := 0
	r := newBackendRegistry(func(dbgen.Backend) (backend.Backend, error) {
		builds++
		return fake.New(fake.Options{}), nil
	})
	tok := func(s string) *string { return &s }
	rows := []dbgen.Backend{{ID: 1, Kind: "exedev", SealedToken: tok("a")}, {ID: 2, Kind: "agent"}}
	r.sync(rows)
	first := r.get(1)
	r.sync(rows)
	if builds != 2 || r.get(1) != first {
		t.Fatalf("an unchanged row must keep its live backend (builds=%d)", builds)
	}
	rows[0].SealedToken = tok("b") // token rotated
	r.sync(rows)
	if r.get(1) == first {
		t.Fatal("a rotated token must rebuild the client")
	}
	r.sync(rows[1:]) // row 1 deleted
	if r.get(1) != nil {
		t.Fatal("a deleted row must be dropped")
	}
	pinned := fake.New(fake.Options{})
	r.pin(9, pinned)
	r.sync(rows[1:])
	if r.get(9) != pinned {
		t.Fatal("a pinned backend survives sync")
	}
}
