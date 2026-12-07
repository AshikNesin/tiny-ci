// Package remote drives a Mac mini agent through the control plane's hub
// as a backend.Backend: it speaks the agent protocol over the WebSocket
// the agent dials out on (PRD §10).
package remote

import (
	"context"
	"fmt"
	"time"

	"github.com/ashiknesin/tiny-ci/backend"
)

// Hub is the narrow surface of srv/agent_hub.go this package needs —
// implemented by the hub, so backend/remote never imports srv (no cycle).
type Hub interface {
	SendToBackend(ctx context.Context, backendID int64, f backend.Frame) error
	// Await waits for a frame of typ about externalID from backendID's
	// agent only.
	Await(ctx context.Context, backendID int64, externalID, typ string, timeout time.Duration) (backend.Frame, error)
	AgentSnapshot(backendID int64) (slots, vms int, vmTool string, online bool)
}

const (
	createTimeout  = 3 * time.Minute // VM boot from a warm image
	destroyTimeout = 60 * time.Second
	listTimeout    = 30 * time.Second
)

// Remote is the Backend for one agent-backed row in `backends`.
type Remote struct {
	hub       Hub
	backendID int64
}

func New(hub Hub, backendID int64) *Remote {
	return &Remote{hub: hub, backendID: backendID}
}

func (r *Remote) Capacity(ctx context.Context) (int, int, error) {
	slots, vms, _, online := r.hub.AgentSnapshot(r.backendID)
	if !online {
		return 0, 0, fmt.Errorf("agent offline")
	}
	return slots - vms, slots, nil
}

func (r *Remote) Create(ctx context.Context, spec backend.Spec) (backend.Instance, error) {
	spec.InstanceID = 0 // the instance id is tiny-ci-internal; the agent keys by Name
	if err := r.hub.SendToBackend(ctx, r.backendID, backend.Frame{
		Type: "create", ID: spec.Name, Spec: &spec,
	}); err != nil {
		return backend.Instance{}, err
	}
	f, err := r.hub.Await(ctx, r.backendID, spec.Name, "created", createTimeout)
	if err != nil {
		return backend.Instance{}, err
	}
	if !f.OK {
		return backend.Instance{}, fmt.Errorf("agent could not start the VM: %s", f.Error)
	}
	return backend.Instance{ExternalID: spec.Name, State: "running"}, nil
}

func (r *Remote) Wait(ctx context.Context, externalID string) (backend.ExitStatus, error) {
	// The scheduler's teardown is webhook-driven; Wait is the runner-exit
	// signal for jobs GitHub never reports (crashed runners).
	f, err := r.hub.Await(ctx, r.backendID, externalID, "exited", 0)
	if err != nil {
		return backend.ExitStatus{}, err
	}
	return backend.ExitStatus{Code: f.Code, Err: f.Error}, nil
}

func (r *Remote) Destroy(ctx context.Context, externalID string) error {
	if err := r.hub.SendToBackend(ctx, r.backendID, backend.Frame{
		Type: "destroy", ID: externalID,
	}); err != nil {
		return nil // agent gone: nothing left to destroy on it
	}
	// Best effort: a missing "destroyed" ack is not an error — the reaper
	// and the orphan sweep will catch anything left behind.
	_, _ = r.hub.Await(ctx, r.backendID, externalID, "destroyed", destroyTimeout)
	return nil
}

func (r *Remote) List(ctx context.Context) ([]backend.Instance, error) {
	// The list request carries a correlation id the agent echoes on its
	// "vms" reply, so the waiter can be keyed like any other frame.
	listID := fmt.Sprintf("list-%d-%d", r.backendID, time.Now().UnixNano())
	if err := r.hub.SendToBackend(ctx, r.backendID, backend.Frame{Type: "list", ID: listID}); err != nil {
		return nil, err
	}
	f, err := r.hub.Await(ctx, r.backendID, listID, "vms", listTimeout)
	if err != nil {
		return nil, err
	}
	out := make([]backend.Instance, 0, len(f.IDs))
	for _, id := range f.IDs {
		out = append(out, backend.Instance{ExternalID: id, State: "running"})
	}
	return out, nil
}
