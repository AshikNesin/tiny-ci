package srv

// The backend registry: one live backend.Backend per backends row, built
// by a factory and kept in step with the table. A row whose connection
// changed (kind, exe.dev token) is rebuilt, a deleted row is dropped, and
// an unchanged row keeps its live client.
//
// The factory is the seam between production and demo: the server's
// default builds exe.dev clients and agent remotes; demo mode (dev.go)
// swaps in fake VMs. The scheduler never knows which.

import (
	"fmt"
	"strconv"
	"sync"

	"github.com/ashiknesin/tiny-ci/backend"
	"github.com/ashiknesin/tiny-ci/backend/exedev"
	"github.com/ashiknesin/tiny-ci/backend/remote"
	"github.com/ashiknesin/tiny-ci/backend/sshgift"
	"github.com/ashiknesin/tiny-ci/db/dbgen"
)

// backendFactory builds the live backend for a row.
type backendFactory func(row dbgen.Backend) (backend.Backend, error)

type registeredBackend struct {
	be          backend.Backend
	fingerprint string // "" = pinned (tests): never rebuilt or dropped
}

type backendRegistry struct {
	factory backendFactory

	mu sync.Mutex
	m  map[int64]registeredBackend
}

func newBackendRegistry(factory backendFactory) *backendRegistry {
	return &backendRegistry{factory: factory, m: map[int64]registeredBackend{}}
}

// connectionFingerprint changes exactly when a row's live client must be
// rebuilt.
func connectionFingerprint(row dbgen.Backend) string {
	token := ""
	if row.SealedToken != nil {
		token = *row.SealedToken
	}
	if row.Kind == "sshgift" {
		return row.Kind + "\x00" + strconv.FormatInt(row.Slots, 10)
	}
	return row.Kind + "\x00" + token
}

// sync brings the registry in line with rows. A row the factory cannot
// build is dropped (and reported), so a broken token never leaves the old
// credential in use.
func (r *backendRegistry) sync(rows []dbgen.Backend) []error {
	var errs []error
	seen := make(map[int64]bool, len(rows))
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, row := range rows {
		seen[row.ID] = true
		cur, ok := r.m[row.ID]
		fp := connectionFingerprint(row)
		if ok && (cur.fingerprint == "" || cur.fingerprint == fp) {
			continue // pinned, or unchanged: keep live state
		}
		be, err := r.factory(row)
		if err != nil {
			delete(r.m, row.ID)
			errs = append(errs, fmt.Errorf("backend %q: %w", row.Name, err))
			continue
		}
		r.m[row.ID] = registeredBackend{be: be, fingerprint: fp}
	}
	for id, cur := range r.m {
		if !seen[id] && cur.fingerprint != "" {
			delete(r.m, id)
		}
	}
	return errs
}

func (r *backendRegistry) get(id int64) backend.Backend {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.m[id].be
}

// pin installs a backend that sync never replaces (tests).
func (r *backendRegistry) pin(id int64, be backend.Backend) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.m[id] = registeredBackend{be: be}
}

// productionBackends is the server's default factory.
func (s *Server) productionBackends(row dbgen.Backend) (backend.Backend, error) {
	switch row.Kind {
	case "exedev":
		token := ""
		if row.SealedToken != nil && *row.SealedToken != "" {
			raw, err := decryptSecret(*row.SealedToken)
			if err != nil {
				return nil, fmt.Errorf("exe.dev token unreadable: %w", err)
			}
			token = string(raw)
		}
		return exedev.New(exedev.Options{Token: token, BaseURL: s.exedevBase, HTTP: s.exedevHTTP}), nil
	case "sshgift":
		return sshgift.New(sshgift.Options{
			Addr:     s.sshgiftAddr,
			HostKey:  s.sshgiftHostKey,
			MaxSlots: int(row.Slots),
		})
	case "agent", kindSession:
		return remote.New(s.hub, row.ID), nil
	}
	return nil, fmt.Errorf("unknown backend kind %q", row.Kind)
}
