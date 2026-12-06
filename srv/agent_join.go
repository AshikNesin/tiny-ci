package srv

// POST /api/agent/join: the `tiny-ci agent join <code>` exchange (PRD §3).
// A one-time code from the dashboard becomes the agent's long-lived token
// (stored hashed; revocable by deleting the agent row).

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/ashiknesin/tiny-ci/db/dbgen"
)

func (s *Server) handleAgentJoin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Code string `json:"code"`
		Name string `json:"name"`
	}
	if err := decodeBody(r, &body); err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	code := strings.TrimSpace(body.Code)
	name := strings.TrimSpace(body.Name)
	if code == "" {
		http.Error(w, "missing join code", http.StatusBadRequest)
		return
	}
	if name == "" {
		name = "mac"
	}

	q := dbgen.New(s.DB)
	backendID, err := q.ClaimJoinCode(r.Context(), dbgen.ClaimJoinCodeParams{
		UsedAt: timePtrNow(), CodeHash: hashToken(code), ExpiresAt: time.Now(),
	})
	if err != nil {
		http.Error(w, "invalid, expired or used join code", http.StatusForbidden)
		return
	}
	token, err := randomToken("agent")
	if err != nil {
		http.Error(w, "token", http.StatusInternalServerError)
		return
	}
	if _, err := q.CreateAgent(r.Context(), dbgen.CreateAgentParams{
		BackendID: backendID, Name: name, TokenHash: hashToken(token),
	}); err != nil {
		http.Error(w, "db error", http.StatusInternalServerError)
		return
	}
	s.audit(r.Context(), "agent:"+name, "agent.join", "")
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"token": token})
}
