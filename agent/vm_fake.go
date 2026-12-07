package agent

// The fake vmManager: each "VM" is a timer, so the whole agent ↔ hub ↔
// scheduler path runs on Linux in tests and `-demo` mode without a Mac.
// Enable with TINY_CI_FAKE_VMS=1 (tiny-ci agent --fake also sets it).

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"sync"
	"time"

	"github.com/ashiknesin/tiny-ci/backend"
)

type fakeVM struct {
	id     string
	done   chan struct{}
	finish sync.Once
}

func (vm *fakeVM) end() { vm.finish.Do(func() { close(vm.done) }) }

type fakeManager struct {
	mu  sync.Mutex
	vms map[string]*fakeVM
}

func newFakeManager() *fakeManager {
	return &fakeManager{vms: map[string]*fakeVM{}}
}

func (m *fakeManager) Tool() string { return "ok" }

func (m *fakeManager) Slots() int { return 2 }

func (m *fakeManager) Create(ctx context.Context, spec backend.Spec) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.vms[spec.Name]; exists {
		return fmt.Errorf("fake vm %s already exists", spec.Name)
	}
	vm := &fakeVM{id: spec.Name, done: make(chan struct{})}
	m.vms[spec.Name] = vm
	go func() {
		secs := time.Duration(float64(4*time.Second) * (0.8 + 0.4*rand.Float64()))
		select {
		case <-time.After(secs):
		case <-vm.done:
		}
		vm.end()
		m.mu.Lock()
		delete(m.vms, spec.Name)
		m.mu.Unlock()
	}()
	return nil
}

func (m *fakeManager) Wait(ctx context.Context, externalID string) (backend.ExitStatus, error) {
	m.mu.Lock()
	vm := m.vms[externalID]
	m.mu.Unlock()
	if vm == nil {
		return backend.ExitStatus{Code: 0}, nil
	}
	select {
	case <-vm.done:
		return backend.ExitStatus{Code: 0}, nil
	case <-ctx.Done():
		return backend.ExitStatus{}, ctx.Err()
	}
}

func (m *fakeManager) Destroy(ctx context.Context, externalID string) error {
	m.mu.Lock()
	vm := m.vms[externalID]
	delete(m.vms, externalID)
	m.mu.Unlock()
	if vm != nil {
		vm.end()
	}
	return nil
}

func (m *fakeManager) List() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, 0, len(m.vms))
	for id := range m.vms {
		out = append(out, id)
	}
	return out
}

// NewFakeManager exposes the fake VM manager for tests, the demo and
// `tiny-ci agent --fake`.
func NewFakeManager() VMManager { return newFakeManager() }

// The VM tools a Mac agent can drive (agent.json "vm_tool", --vm-tool).
const (
	VMToolAuto      = "auto"
	VMToolContainer = "container"
	VMToolOrbstack  = "orbstack"
)

// NewVMManager picks the machine's VM implementation for `tiny-ci agent`:
// the fake when explicitly enabled (dev, CI, -demo), otherwise the named
// tool, where "" or "auto" means Apple's container if it is installed and
// OrbStack if only that is.
func NewVMManager(tool string) (VMManager, error) {
	if os.Getenv("TINY_CI_FAKE_VMS") == "1" {
		return newFakeManager(), nil
	}
	return newOSVMManager(tool)
}
