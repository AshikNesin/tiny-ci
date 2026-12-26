package srv

// /api/v1 — the JSON API the React UI (web/) talks to. It speaks the groot
// shell's wire contract so the vendored shell code (API client, auth
// store, layout) works unchanged:
//
//	2xx → {"success": true, "data": <payload>}
//	4xx/5xx → {"success": false, "error": {"code": "...", "message": "..."}}
//	401 from the session guard carries code SESSION_INVALID, which signs
//	the client out.
//
// Auth is the browser session cookie (tci_session), never a bearer token —
// the bearer surface is the agent join and the agent WebSocket only.

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/ashiknesin/tiny-ci/groot/core/api"
)

// writeJSON sends a v1 success envelope.
func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	_ = enc.Encode(map[string]any{"success": true, "data": data})
}

// writeErr sends a v1 error envelope.
func writeErr(w http.ResponseWriter, status int, msg string) {
	writeEnvelopeErr(w, status, "ERROR", msg)
}

func writeEnvelopeErr(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	_ = enc.Encode(map[string]any{
		"success": false,
		"error":   map[string]string{"code": code, "message": msg},
	})
}

// sessionUser is the shell's SessionUser wire type. tiny-ci has a single
// admin, so it is a constant.
type sessionUser struct {
	ID    int64  `json:"id"`
	Email string `json:"email"`
	Name  string `json:"name"`
}

var adminUser = sessionUser{ID: 1, Email: "admin", Name: "Admin"}

// v1 guards a session-only route: same-origin check (api.SameOrigin: a
// browser's cross-site write is refused; the session cookie is SameSite=Lax
// already, this is the second layer), session cookie.
func (s *Server) v1(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !api.SameOrigin(r) {
			writeEnvelopeErr(w, http.StatusForbidden, "FORBIDDEN", "cross-site request refused")
			return
		}
		if !s.validSession(r) {
			writeEnvelopeErr(w, http.StatusUnauthorized, "SESSION_INVALID", "Your session has expired. Sign in again.")
			return
		}
		next(w, r)
	}
}

// v1Public is v1 without the session requirement (sign-in routes).
func (s *Server) v1Public(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !api.SameOrigin(r) {
			writeEnvelopeErr(w, http.StatusForbidden, "FORBIDDEN", "cross-site request refused")
			return
		}
		next(w, r)
	}
}

// decodeBody reads a JSON request body into out (limit 1 MB).
func decodeBody(r *http.Request, out any) error {
	if r.Body == nil {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("read body: %w", err)
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("body must be valid JSON")
	}
	return nil
}

// v1Routes registers every /api/v1 route on mux (the single canonical
// table lives in routes.go).
func (s *Server) v1Routes(mux *http.ServeMux) {
	// Auth (no session required).
	mux.HandleFunc("GET /api/v1/auth/setup", s.v1Public(s.handleV1SetupStatus))
	mux.HandleFunc("POST /api/v1/auth/setup", s.v1Public(s.handleV1Setup))
	mux.HandleFunc("POST /api/v1/auth/login", s.v1Public(s.handleV1Login))
	mux.HandleFunc("POST /api/v1/auth/logout", s.v1Public(s.handleV1Logout))
	mux.HandleFunc("GET /api/v1/auth/me", s.v1(s.handleV1Me))

	// Jobs.
	mux.HandleFunc("GET /api/v1/jobs", s.v1(s.handleV1Jobs))
	mux.HandleFunc("GET /api/v1/jobs/{id}", s.v1(s.handleV1JobDetail))

	// Router.
	mux.HandleFunc("GET /api/v1/router", s.v1(s.handleV1Routes))
	mux.HandleFunc("POST /api/v1/router", s.v1(s.handleV1CreateRoute))
	mux.HandleFunc("PATCH /api/v1/router/{id}", s.v1(s.handleV1UpdateRoute))
	mux.HandleFunc("DELETE /api/v1/router/{id}", s.v1(s.handleV1DeleteRoute))
	mux.HandleFunc("POST /api/v1/router/{id}/move", s.v1(s.handleV1MoveRoute))

	// Backends.
	mux.HandleFunc("GET /api/v1/backends", s.v1(s.handleV1Backends))
	mux.HandleFunc("POST /api/v1/backends", s.v1(s.handleV1CreateBackend))
	mux.HandleFunc("PATCH /api/v1/backends/{id}", s.v1(s.handleV1UpdateBackend))
	mux.HandleFunc("DELETE /api/v1/backends/{id}", s.v1(s.handleV1DeleteBackend))
	mux.HandleFunc("POST /api/v1/backends/{id}/join-code", s.v1(s.handleV1JoinCode))

	// External GitHub Actions providers.
	mux.HandleFunc("GET /api/v1/providers", s.v1(s.handleV1Providers))
	mux.HandleFunc("POST /api/v1/providers", s.v1(s.handleV1CreateProvider))
	mux.HandleFunc("PATCH /api/v1/providers/{id}", s.v1(s.handleV1UpdateProvider))
	mux.HandleFunc("DELETE /api/v1/providers/{id}", s.v1(s.handleV1DeleteProvider))

	// Cloud sessions.
	mux.HandleFunc("GET /api/v1/sessions", s.v1(s.handleV1Sessions))
	mux.HandleFunc("POST /api/v1/session-keys", s.v1(s.handleV1CreateSessionKey))
	mux.HandleFunc("DELETE /api/v1/session-keys/{id}", s.v1(s.handleV1RevokeSessionKey))

	// Profiles.
	mux.HandleFunc("GET /api/v1/profiles", s.v1(s.handleV1Profiles))
	mux.HandleFunc("POST /api/v1/profiles", s.v1(s.handleV1CreateProfile))
	mux.HandleFunc("PATCH /api/v1/profiles/{name}", s.v1(s.handleV1UpdateProfile))
	mux.HandleFunc("DELETE /api/v1/profiles/{name}", s.v1(s.handleV1DeleteProfile))

	// Caches.
	mux.HandleFunc("GET /api/v1/caches", s.v1(s.handleV1Caches))
	mux.HandleFunc("DELETE /api/v1/caches/{repoId}/{backendId}", s.v1(s.handleV1DeleteCache))

	// Repositories.
	mux.HandleFunc("GET /api/v1/repos", s.v1(s.handleV1Repos))
	mux.HandleFunc("PATCH /api/v1/repos/{id}", s.v1(s.handleV1UpdateRepo))

	// GitHub App (manifest flow; the two callbacks are GitHub's browser
	// redirects: no envelope, they redirect).
	mux.HandleFunc("GET /api/v1/github", s.v1(s.handleV1GithubStatus))
	mux.HandleFunc("POST /api/v1/github/manifest", s.v1(s.handleV1GithubManifest))
	mux.HandleFunc("POST /api/v1/github/install", s.v1(s.handleV1GithubInstall))
	mux.HandleFunc("POST /api/v1/github/disconnect", s.v1(s.handleV1GithubDisconnect))
	mux.HandleFunc("GET /api/v1/github/callback", s.githubCallback("manifest", s.completeGithubManifest))
	mux.HandleFunc("GET /api/v1/github/installed", s.githubCallback("installed", s.completeGithubInstall))

	// Settings.
	mux.HandleFunc("POST /api/v1/settings/password", s.v1(s.handleV1ChangePassword))

	// Anything else under /api/v1 is a JSON 404, never the SPA shell.
	mux.HandleFunc("/api/v1/", s.v1Public(func(w http.ResponseWriter, r *http.Request) {
		writeErr(w, http.StatusNotFound, "no such endpoint: "+r.Method+" "+r.URL.Path)
	}))
}
