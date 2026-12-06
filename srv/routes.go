package srv

import "net/http"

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

	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})
	return mux
}
