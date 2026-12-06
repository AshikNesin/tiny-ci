// Package backend defines the one interface every place jobs can run
// implements (PRD §6): create an instance from a spec, report when the
// runner process exits, destroy it, and list live instances for orphan
// sweeps. Everything above this interface is backend-agnostic.
package backend

import "context"

// Spec is what a backend needs to create one job VM. The JIT config is the
// one-job runner credential minted per job; it is passed through memory only
// and must never be persisted or logged.
type Spec struct {
	// InstanceID is tiny-ci's own instance row id, used as the backend-side
	// identifier where the backend has none of its own (agent slots).
	InstanceID int64
	// Name is the external VM name (tci-<id>); exe.dev VMs are named with it.
	Name     string
	Profile  string
	Arch     string // arm64 | amd64 | either
	CPU      int
	MemoryMB int
	DiskGB   int
	// Image is the warm-image reference for the profile on this backend
	// (an OCI image on the Mac, a golden VM / image name on exe.dev).
	Image string
	// JITConfig is the encoded config for `run.sh --jitconfig`.
	JITConfig string
	// CacheMode is read-write, read-only or none (cache trust, PRD §8).
	CacheMode string
	// RepoFullName is used to select the per-repo cache.
	RepoFullName string
	// MaxMinutes is the profile's job ceiling; backends that can enforce a
	// hard limit (exe.dev --exp-like flags, container --time) should.
	MaxMinutes int
}

// Instance is a VM a backend created.
type Instance struct {
	// ExternalID is the backend's own identifier (the exe.dev VM name, the
	// agent slot id). It is what Wait/Destroy/List speak.
	ExternalID string
	State      string // provisioning | running | destroyed
}

// ExitStatus is how the runner process inside a VM ended.
type ExitStatus struct {
	Code int
	Err  string
}

// Backend is one place jobs run: the Mac mini (via the agent, wrapped by
// backend/remote) or exe.dev (backend/exedev). All calls are idempotent
// where the operation allows it; Destroy must be safe on an unknown id.
type Backend interface {
	// Capacity reports the backend's own view of free and total slots.
	// The scheduler's instances table stays the authority for routing;
	// this is the cross-check and liveness probe.
	Capacity(ctx context.Context) (free, total int, err error)
	// Create boots a fresh VM from the profile's image and starts the
	// runner in it. It returns once the VM exists, not when the job ends.
	Create(ctx context.Context, spec Spec) (Instance, error)
	// Wait blocks until the runner process in the VM exits (or ctx ends).
	Wait(ctx context.Context, externalID string) (ExitStatus, error)
	// Destroy deletes the VM and its disk. Idempotent.
	Destroy(ctx context.Context, externalID string) error
	// List returns the backend's live instances (for orphan sweeps).
	List(ctx context.Context) ([]Instance, error)
}
