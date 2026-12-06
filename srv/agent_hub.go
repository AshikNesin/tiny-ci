package srv

// agent_hub: the WebSocket endpoint Mac agents dial out to (PRD §10 agent
// protocol). The Mac needs no inbound ports; the control plane sends
// create/destroy frames and receives hello/created/exited/destroyed.
//
// The hub also implements the narrow backend/remote.Hub interface, so the
// scheduler can drive a Mac like any other Backend through backend/remote.

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/ashiknesin/tiny-ci/backend"
	"github.com/ashiknesin/tiny-ci/db/dbgen"
)

const (
	agentPingEvery   = 20 * time.Second
	agentStaleAfter  = 90 * time.Second
	agentSendTimeout = 15 * time.Second
)

// hubEvent is what the hub tells the scheduler about asynchronously.
type hubEvent struct {
	Kind       string // "hello", "gone", "exited"
	BackendID  int64
	AgentID    int64
	ExternalID string
	ExitCode   int
}

type agentConn struct {
	agentID   int64
	backendID int64
	conn      *websocket.Conn
	writeMu   sync.Mutex

	mu        sync.Mutex
	lastPong  time.Time
	slots     int
	vms       int
	vmTool    string
	helloName string
}

func (c *agentConn) snapshot() (slots, vms int, vmTool string, stale bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.slots, c.vms, c.vmTool, time.Since(c.lastPong) > agentStaleAfter
}

func (c *agentConn) send(ctx context.Context, f backend.Frame) error {
	raw, err := f.Encode()
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, agentSendTimeout)
	defer cancel()
	return c.conn.Write(ctx, websocket.MessageText, raw)
}

type agentHub struct {
	s  *Server
	mu sync.Mutex
	// conns by agent row id.
	conns map[int64]*agentConn
	// waiters for request/response frames by instance external id. Each
	// waiter wants one frame type.
	waiters map[string][]*hubWaiter
	// mailbox holds frames that arrived before their waiter registered
	// (one slot per id+type): an agent replies to a create within
	// milliseconds, faster than the caller can call Await.
	mailbox map[string]backend.Frame
	// scheduler's event queue (set by the scheduler before serving).
	events chan hubEvent
}

type hubWaiter struct {
	typ string
	ch  chan backend.Frame
}

func newAgentHub(s *Server) *agentHub {
	return &agentHub{
		s:       s,
		conns:   map[int64]*agentConn{},
		waiters: map[string][]*hubWaiter{},
		mailbox: map[string]backend.Frame{},
	}
}

// setScheduler wires the hub's asynchronous events into the scheduler loop.
func (h *agentHub) setScheduler(events chan hubEvent) { h.events = events }

// ---- Hub interface for backend/remote (no import cycle: remote depends
// only on this surface, implemented here) ----

// SendToBackend delivers a frame to the agent serving backendID. It is an
// error when no agent is connected.
func (h *agentHub) SendToBackend(ctx context.Context, backendID int64, f backend.Frame) error {
	c := h.connFor(backendID)
	if c == nil {
		return fmt.Errorf("no agent connected for backend %d", backendID)
	}
	return c.send(ctx, f)
}

// Await waits for the next frame of typ with the instance's id. A frame
// that arrived just before this call is replayed from the mailbox, so
// send-then-await is safe.
func (h *agentHub) Await(ctx context.Context, externalID, typ string, timeout time.Duration) (backend.Frame, error) {
	key := externalID + ":" + typ
	h.mu.Lock()
	if f, ok := h.mailbox[key]; ok {
		delete(h.mailbox, key)
		h.mu.Unlock()
		return f, nil
	}
	w := &hubWaiter{typ: typ, ch: make(chan backend.Frame, 1)}
	h.waiters[externalID] = append(h.waiters[externalID], w)
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.waiters[externalID] = removeWaiter(h.waiters[externalID], w)
	}()

	var timeoutCh <-chan time.Time
	if timeout > 0 {
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		timeoutCh = timer.C
	}
	select {
	case f := <-w.ch:
		return f, nil
	case <-timeoutCh:
		return backend.Frame{}, fmt.Errorf("timed out waiting for agent %s", typ)
	case <-ctx.Done():
		return backend.Frame{}, ctx.Err()
	}
}

// AgentSnapshot reports the connected agent's slots, live VMs and VM-tool
// status for a backend (0,0,"",false when no agent is connected).
func (h *agentHub) AgentSnapshot(backendID int64) (slots, vms int, vmTool string, online bool) {
	c := h.connFor(backendID)
	if c == nil {
		return 0, 0, "", false
	}
	slots, vms, vmTool, stale := c.snapshot()
	return slots, vms, vmTool, !stale
}

func (h *agentHub) connFor(backendID int64) *agentConn {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, c := range h.conns {
		if c.backendID == backendID {
			return c
		}
	}
	return nil
}

func removeWaiter(list []*hubWaiter, w *hubWaiter) []*hubWaiter {
	for i, cand := range list {
		if cand == w {
			return append(list[:i], list[i+1:]...)
		}
	}
	return list
}

// notifyWaiters hands a frame to the first waiter registered for its id
// that wants this frame type. With no matching waiter, the frame is kept
// in the mailbox (single slot per id+type) for a waiter that registers a
// moment later.
func (h *agentHub) notifyWaiters(f backend.Frame) {
	if f.ID == "" {
		return
	}
	h.mu.Lock()
	list := h.waiters[f.ID]
	for i, w := range list {
		if w.typ == f.Type {
			h.waiters[f.ID] = append(list[:i], list[i+1:]...)
			h.mu.Unlock()
			select {
			case w.ch <- f:
			default:
			}
			return
		}
	}
	if len(h.mailbox) > 512 { // bound memory; unmatched frames are advisory
		for k := range h.mailbox {
			delete(h.mailbox, k)
			if len(h.mailbox) <= 256 {
				break
			}
		}
	}
	h.mailbox[f.ID+":"+f.Type] = f
	h.mu.Unlock()
}

func (h *agentHub) pushEvent(ev hubEvent) {
	if h.events == nil {
		return
	}
	select {
	case h.events <- ev:
	default: // scheduler queue full: it ticks anyway
	}
}

// ---- HTTP endpoint ----

// handleAgentWS upgrades /agent/ws after bearer-token auth.
func (h *agentHub) handleAgentWS(w http.ResponseWriter, r *http.Request) {
	auth := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if !strings.HasPrefix(auth, prefix) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="tiny-ci"`)
		http.Error(w, "missing agent token", http.StatusUnauthorized)
		return
	}
	token := strings.TrimPrefix(auth, prefix)
	agent, err := dbgen.New(h.s.DB).GetAgentByToken(r.Context(), hashToken(token))
	if err != nil {
		http.Error(w, "invalid agent token", http.StatusUnauthorized)
		return
	}
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{})
	if err != nil {
		return
	}
	c := &agentConn{
		agentID:   agent.ID,
		backendID: agent.BackendID,
		conn:      conn,
		lastPong:  time.Now(),
		slots:     int(agent.Slots),
		vmTool:    agent.VmTool,
	}
	h.mu.Lock()
	old := h.conns[agent.ID]
	h.conns[agent.ID] = c
	h.mu.Unlock()
	if old != nil {
		_ = old.conn.Close(websocket.StatusGoingAway, "replaced by a new connection")
	}
	slog.Info("agent hub: agent connected", "agent", agent.Name, "backend", agent.BackendID)

	go h.readLoop(c)
	go h.pingLoop(c)
}

func (h *agentHub) readLoop(c *agentConn) {
	ctx := context.Background()
	for {
		_, data, err := c.conn.Read(ctx)
		if err != nil {
			h.dropConn(c, "read error")
			return
		}
		f, ok := backend.DecodeFrame(data)
		if !ok {
			slog.Warn("agent hub: malformed frame", "agent", c.agentID)
			continue
		}
		switch f.Type {
		case "hello", "pong":
			c.mu.Lock()
			c.lastPong = time.Now()
			if f.Slots > 0 {
				c.slots = f.Slots
			}
			c.vms = f.VMs
			if f.VMTool != "" {
				c.vmTool = f.VMTool
			}
			if f.Name != "" {
				c.helloName = f.Name
			}
			c.mu.Unlock()
			q := dbgen.New(h.s.DB)
			if f.Type == "hello" {
				_ = q.AgentHello(ctx, dbgen.AgentHelloParams{
					Slots: int64(f.Slots), Version: f.Version, VmTool: f.VMTool,
					LastSeenAt: timePtr(time.Now()), ID: c.agentID,
				})
				h.pushEvent(hubEvent{Kind: "hello", BackendID: c.backendID, AgentID: c.agentID})
				_ = q.TouchAgent(ctx, dbgen.TouchAgentParams{LastSeenAt: timePtr(time.Now()), ID: c.agentID})
			} else {
				_ = q.TouchAgent(ctx, dbgen.TouchAgentParams{LastSeenAt: timePtr(time.Now()), ID: c.agentID})
			}
		case "created", "destroyed", "vms":
			h.notifyWaiters(f)
		case "exited":
			h.notifyWaiters(f)
			h.pushEvent(hubEvent{Kind: "exited", BackendID: c.backendID, ExternalID: f.ID, ExitCode: f.Code})
		default:
			// Unknown frame types are ignored (protocol may grow).
		}
	}
}

func (h *agentHub) pingLoop(c *agentConn) {
	ticker := time.NewTicker(agentPingEvery)
	defer ticker.Stop()
	for range ticker.C {
		if _, _, _, stale := c.snapshot(); stale {
			h.dropConn(c, "stale")
			return
		}
		if err := c.send(context.Background(), backend.Frame{Type: "ping"}); err != nil {
			h.dropConn(c, "send error")
			return
		}
	}
}

func (h *agentHub) dropConn(c *agentConn, why string) {
	h.mu.Lock()
	if h.conns[c.agentID] == c {
		delete(h.conns, c.agentID)
	}
	h.mu.Unlock()
	_ = c.conn.Close(websocket.StatusNormalClosure, why)
	slog.Info("agent hub: agent disconnected", "agent", c.agentID, "backend", c.backendID, "why", why)
	h.pushEvent(hubEvent{Kind: "gone", BackendID: c.backendID, AgentID: c.agentID})
}

// markStaleAgentsOffline is called by the scheduler's tick: agents whose
// last_seen is older than the staleness window go offline in the DB, which
// the router sees as an unhealthy backend (PRD §5 health). Connected
// agents pong every ping interval, so they never cross the cutoff.
func (h *agentHub) markStaleAgentsOffline(ctx context.Context) {
	_ = dbgen.New(h.s.DB).MarkStaleAgentsOffline(ctx, timePtr(time.Now().Add(-agentStaleAfter)))
}

func timePtr(t time.Time) *time.Time { return &t }
