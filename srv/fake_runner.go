package srv

// Fake GitHub Actions runner protocol for tests and demo mode. A relay
// mints a JIT config whose URLs point here; the client then claims a
// synthetic job and completejob records the outputs tiny-ci returned.

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

type fakeRunnerHub struct {
	mu        sync.Mutex
	baseURL   string
	nextID    int64
	runners   map[int64]*fakeRunner
	outputs   map[string]map[string]string // runner name → outputs
	completed map[string]string            // runner name → conclusion
}

type fakeRunner struct {
	ID     int64
	Name   string
	Labels []string
	Key    *rsa.PrivateKey
	Client string
}

func newFakeRunnerHub() *fakeRunnerHub {
	return &fakeRunnerHub{
		runners:   map[int64]*fakeRunner{},
		outputs:   map[string]map[string]string{},
		completed: map[string]string{},
	}
}

func (h *fakeRunnerHub) setBase(url string) {
	h.mu.Lock()
	h.baseURL = strings.TrimRight(url, "/")
	h.mu.Unlock()
}

func (h *fakeRunnerHub) mint(name string, labels []string) (id int64, encoded string, err error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return 0, "", err
	}
	h.mu.Lock()
	h.nextID++
	id = h.nextID
	clientID := fmt.Sprintf("client-%d", id)
	h.runners[id] = &fakeRunner{ID: id, Name: name, Labels: labels, Key: key, Client: clientID}
	base := h.baseURL
	h.mu.Unlock()
	server := fmt.Sprintf("%s/runner/%d", base, id)
	auth := server + "/token"
	encoded, err = encodeJITConfig(strconv.FormatInt(id, 10), name, server, clientID, auth, key)
	return id, encoded, err
}

func (h *fakeRunnerHub) relayOutputs(runnerName string) map[string]string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.outputs[runnerName]
}

func (h *fakeRunnerHub) lastOutputs() map[string]string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var last map[string]string
	for _, o := range h.outputs {
		last = o
	}
	return last
}

func (h *fakeRunnerHub) mount(mux *http.ServeMux) {
	mux.HandleFunc("POST /runner/{id}/token", h.handleToken)
	mux.HandleFunc("POST /runner/{id}/session", h.handleSession)
	mux.HandleFunc("GET /runner/{id}/message", h.handleMessage)
	mux.HandleFunc("POST /runner/{id}/acknowledge", h.handleAck)
	mux.HandleFunc("DELETE /runner/{id}/session", h.handleClose)
	mux.HandleFunc("POST /run/{id}/acquirejob", h.handleAcquire)
	mux.HandleFunc("POST /run/{id}/completejob", h.handleComplete)
}

func (h *fakeRunnerHub) runner(r *http.Request) *fakeRunner {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.runners[id]
}

func (h *fakeRunnerHub) handleToken(w http.ResponseWriter, r *http.Request) {
	if h.runner(r) == nil {
		http.Error(w, "no runner", http.StatusNotFound)
		return
	}
	writeFakeJSON(w, map[string]any{"access_token": "runner-token", "expires_in": 300})
}

func (h *fakeRunnerHub) handleSession(w http.ResponseWriter, r *http.Request) {
	rn := h.runner(r)
	if rn == nil {
		http.Error(w, "no runner", http.StatusNotFound)
		return
	}
	writeFakeJSON(w, map[string]any{"sessionId": fmt.Sprintf("sess-%d", rn.ID)})
}

func (h *fakeRunnerHub) handleMessage(w http.ResponseWriter, r *http.Request) {
	rn := h.runner(r)
	if rn == nil {
		http.Error(w, "no runner", http.StatusNotFound)
		return
	}
	h.mu.Lock()
	base := h.baseURL
	h.mu.Unlock()
	body, _ := json.Marshal(map[string]any{
		"runner_request_id": fmt.Sprintf("req-%d", rn.ID),
		"run_service_url":   fmt.Sprintf("%s/run/%d", base, rn.ID),
		"billing_owner_id":  "1",
	})
	writeFakeJSON(w, map[string]any{
		"messageType": "RunnerJobRequest",
		"body":        string(body),
	})
}

func (h *fakeRunnerHub) handleAck(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
}

func (h *fakeRunnerHub) handleClose(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
}

func (h *fakeRunnerHub) handleAcquire(w http.ResponseWriter, r *http.Request) {
	rn := h.runner(r)
	if rn == nil {
		http.Error(w, "no runner", http.StatusNotFound)
		return
	}
	h.mu.Lock()
	base := h.baseURL
	h.mu.Unlock()
	writeFakeJSON(w, map[string]any{
		"jobId":          fmt.Sprintf("job-%d", rn.ID),
		"jobDisplayName": "relay",
		"billingOwnerId": "1",
		"plan":           map[string]string{"planId": "plan-1"},
		"resources": map[string]any{
			"endpoints": []map[string]any{{
				"name": "SystemVssConnection",
				"url":  fmt.Sprintf("%s/run/%d/", base, rn.ID),
				"authorization": map[string]any{
					"parameters": map[string]string{"AccessToken": "job-token"},
				},
			}},
		},
	})
}

func (h *fakeRunnerHub) handleComplete(w http.ResponseWriter, r *http.Request) {
	rn := h.runner(r)
	if rn == nil {
		http.Error(w, "no runner", http.StatusNotFound)
		return
	}
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	var body struct {
		Conclusion string `json:"conclusion"`
		Outputs    map[string]struct {
			Value string `json:"value"`
		} `json:"outputs"`
	}
	_ = json.Unmarshal(raw, &body)
	outs := map[string]string{}
	for k, v := range body.Outputs {
		outs[k] = v.Value
	}
	h.mu.Lock()
	h.outputs[rn.Name] = outs
	h.completed[rn.Name] = body.Conclusion
	h.mu.Unlock()
	w.WriteHeader(http.StatusOK)
}
