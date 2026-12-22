package srv

import (
	"net/http"
	"strings"
)

// handler is what Serve listens with: the route table behind the security
// headers every response carries.
func (s *Server) handler() http.Handler {
	routes := s.routes()
	https := strings.HasPrefix(s.baseURL, "https://")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		// The dashboard holds admin controls: never framed (clickjacking),
		// no plugins, no <base> rewrites.
		h.Set("Content-Security-Policy", "frame-ancestors 'none'; object-src 'none'; base-uri 'self'")
		if https {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		routes.ServeHTTP(w, r)
	})
}

// routes is the single canonical route table, used by Serve and by tests.
// Registration happens only here; the handlers live in the api_*.go /
// github_*.go files next to the surface they serve.
func (s *Server) routes() *http.ServeMux {
	mux := http.NewServeMux()

	// GitHub webhooks (HMAC with the app's webhook secret).
	mux.HandleFunc("POST /webhook", s.handleWebhook)

	// UI: the React app (web/, embedded) and its JSON API (/api/v1,
	// session auth). Every path the table does not claim falls through to
	// the SPA.
	s.v1Routes(mux)
	mux.Handle("/", spaHandler(s.uiFS))

	// Agent: join (bearer-style one-time code) and the WebSocket.
	mux.HandleFunc("POST /api/agent/join", s.handleAgentJoin)
	mux.HandleFunc("GET /agent/ws", s.hub.handleAgentWS)

	// Cloud sessions (session key, sessions.go).
	mux.HandleFunc("GET /session/ws", s.withSessionKey(s.hub.handleSessionWS))
	mux.HandleFunc("GET /api/session/check", s.withSessionKey(s.handleSessionCheck))
	mux.HandleFunc("GET /api/session/status", s.withSessionKey(s.handleSessionStatus))
	mux.HandleFunc("GET /api/session/binary", s.withSessionKey(s.handleSessionBinary))

	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})
	return mux
}
