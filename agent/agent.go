// Package agent is `tiny-ci agent`: the process that runs on the Mac mini
// and dials out to the control plane over one WebSocket (PRD §10). It
// creates and destroys per-job Linux VMs through a vmManager — Apple's
// `container` tool or OrbStack on macOS, a fake for development and tests — and never
// accepts inbound connections.
package agent

import (
	"context"
	"crypto/rand"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/ashiknesin/tiny-ci/backend"
)

// Version is the agent's reported version (matches the binary).
var Version = "0.1.0"

// Config is the persisted agent configuration (agent.json).
type Config struct {
	Server string `json:"server"` // control plane base URL, https://…
	Token  string `json:"token"`  // agent bearer token
	Name   string `json:"name"`   // machine name shown in the dashboard
	Slots  int    `json:"slots"`  // concurrent VM slots on this machine
	// VMTool is "auto" (default), "container" or "orbstack".
	VMTool string `json:"vm_tool,omitempty"`
}

// VMManager is what actually runs job VMs on the machine.
type VMManager interface {
	// Create starts a VM from the spec and the runner in it. Returns once
	// the VM is up; the runner keeps running afterwards.
	Create(ctx context.Context, spec backend.Spec) error
	// Wait blocks until the runner process in the VM exits.
	Wait(ctx context.Context, externalID string) (backend.ExitStatus, error)
	// Destroy kills the VM and reclaims its disk. Idempotent.
	Destroy(ctx context.Context, externalID string) error
	// List returns live VM ids.
	List() []string
	// Tool reports the VM tool's health: "ok" | "missing" | "broken".
	Tool() string
}

// Agent connects to the control plane and serves it.
type Agent struct {
	cfg Config
	vm  VMManager

	writeMu sync.Mutex
	conn    *websocket.Conn
}

// New builds an agent around a vmManager (tests pass a fake).
func New(cfg Config, vm VMManager) *Agent {
	if cfg.Slots <= 0 {
		cfg.Slots = 2
	}
	return &Agent{cfg: cfg, vm: vm}
}

// Run dials the control plane and serves until ctx ends, reconnecting with
// backoff. Running jobs continue while disconnected (the runner talks to
// GitHub directly, PRD §10); the agent re-reports them on reconnect.
func (a *Agent) Run(ctx context.Context) error {
	backoff := time.Second
	for {
		if err := a.serveOnce(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("agent: connection lost, reconnecting", "error", err, "in", backoff)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 30*time.Second) // reset in serveOnce
	}
}

func (a *Agent) serveOnce(ctx context.Context) error {
	url := a.cfg.Server
	url = strings.TrimRight(url, "/")
	url = strings.Replace(url, "https://", "wss://", 1)
	url = strings.Replace(url, "http://", "ws://", 1)
	url += "/agent/ws"

	conn, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{
		HTTPHeader: authHeader(a.cfg.Token),
	})
	if err != nil {
		return fmt.Errorf("dial %s: %w", url, err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "bye")
	a.setConn(conn)
	slog.Info("agent: connected to control plane", "server", a.cfg.Server)

	// hello: version, slots, VM tool status, live VMs.
	if err := a.send(backend.Frame{
		Type: "hello", Name: a.cfg.Name, Version: Version,
		Slots: a.cfg.Slots, VMTool: a.vm.Tool(), VMs: len(a.vm.List()),
	}); err != nil {
		return err
	}

	readCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	for {
		_, data, err := conn.Read(readCtx)
		if err != nil {
			return err
		}
		f, ok := backend.DecodeFrame(data)
		if !ok {
			slog.Warn("agent: malformed frame")
			continue
		}
		a.handleFrame(ctx, f)
	}
}

func (a *Agent) setConn(c *websocket.Conn) {
	a.writeMu.Lock()
	a.conn = c
	a.writeMu.Unlock()
}

func (a *Agent) send(f backend.Frame) error {
	raw, err := f.Encode()
	if err != nil {
		return err
	}
	a.writeMu.Lock()
	defer a.writeMu.Unlock()
	if a.conn == nil {
		return fmt.Errorf("not connected")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return a.conn.Write(ctx, websocket.MessageText, raw)
}

// handleFrame reacts to one control-plane frame. The JIT config inside a
// create spec is never logged.
func (a *Agent) handleFrame(ctx context.Context, f backend.Frame) {
	switch f.Type {
	case "ping":
		_ = a.send(backend.Frame{Type: "pong", VMs: len(a.vm.List()), Slots: a.cfg.Slots, VMTool: a.vm.Tool()})
	case "create":
		spec := backend.Spec{}
		if f.Spec != nil {
			spec = *f.Spec
		}
		go func() {
			if err := a.vm.Create(ctx, spec); err != nil {
				_ = a.send(backend.Frame{Type: "created", ID: f.ID, Error: err.Error()})
				return
			}
			_ = a.send(backend.Frame{Type: "created", ID: f.ID, OK: true})
			// The runner is ephemeral: report when its process exits.
			go func() {
				st, err := a.vm.Wait(ctx, f.ID)
				if err != nil {
					return // context ended (reconnect): the VM list re-syncs
				}
				_ = a.send(backend.Frame{Type: "exited", ID: f.ID, Code: st.Code, Error: st.Err})
			}()
		}()
	case "destroy":
		go func() {
			err := a.vm.Destroy(ctx, f.ID)
			fr := backend.Frame{Type: "destroyed", ID: f.ID, OK: true}
			if err != nil {
				fr.Error = err.Error()
			}
			_ = a.send(fr)
		}()
	case "list":
		go func() {
			ids := a.vm.List()
			_ = a.send(backend.Frame{Type: "vms", ID: f.ID, IDs: ids})
		}()
	default:
		// unknown types are ignored so the protocol can grow
	}
}

// authHeader builds the dial headers carrying the agent token.
func authHeader(token string) map[string][]string {
	return map[string][]string{"Authorization": {"Bearer " + token}}
}

// randomHex is used for join-code-friendly identifiers.
func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return fmt.Sprintf("%x", b)
}
