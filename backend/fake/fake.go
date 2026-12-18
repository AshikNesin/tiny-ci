// Package fake is an in-memory backend.Backend for tests and `-demo` mode:
// every VM is a timer that "runs a job" for a few seconds and exits. It
// implements the same contract as exedev/remote so the scheduler, hub and
// webhook paths run unchanged against it.
package fake

import (
	"context"
	"fmt"
	"math/rand"
	"sync"
	"time"

	"github.com/ashiknesin/tiny-ci/backend"
)

// Options: RunSeconds is how long each fake job runs (jittered ±20%);
// CreateFailures makes the first N Creates fail, to exercise routing
// fallback and health tracking; Slots is the reported capacity.
type Options struct {
	RunSeconds     int
	CreateFailures int
	Slots          int
	// BootDelay holds Create back, as a VM that is still booting.
	BootDelay time.Duration
	// Exit is how each runner ends when its time runs out (default: code 0).
	Exit backend.ExitStatus
}

type fakeVM struct {
	id      string
	started time.Time
	done    chan struct{}
	finish  sync.Once
}

// done closes exactly once, whether the job's timer ran out or Destroy
// killed the VM.
func (vm *fakeVM) end() { vm.finish.Do(func() { close(vm.done) }) }

// Backend is a fake backend.
type Backend struct {
	opt  Options
	mu   sync.Mutex
	vms  map[string]*fakeVM
	wait map[string][]chan backend.ExitStatus
	// failures counts how many Creates have failed so far.
	failures int
}

func New(opt Options) *Backend {
	if opt.RunSeconds <= 0 {
		opt.RunSeconds = 4
	}
	if opt.Slots <= 0 {
		opt.Slots = 4
	}
	return &Backend{opt: opt, vms: map[string]*fakeVM{}, wait: map[string][]chan backend.ExitStatus{}}
}

func (b *Backend) Capacity(ctx context.Context) (int, int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.opt.Slots - len(b.vms), b.opt.Slots, nil
}

func (b *Backend) Create(ctx context.Context, spec backend.Spec) (backend.Instance, error) {
	b.mu.Lock()
	if b.failures < b.opt.CreateFailures {
		b.failures++
		b.mu.Unlock()
		return backend.Instance{}, fmt.Errorf("fake: injected create failure %d", b.failures)
	}
	if _, exists := b.vms[spec.Name]; exists {
		b.mu.Unlock()
		return backend.Instance{}, fmt.Errorf("fake: vm %s already exists", spec.Name)
	}
	secs := float64(b.opt.RunSeconds) * (0.8 + 0.4*rand.Float64())
	vm := &fakeVM{id: spec.Name, started: time.Now(), done: make(chan struct{})}
	b.vms[spec.Name] = vm
	b.mu.Unlock()
	if b.opt.BootDelay > 0 {
		time.Sleep(b.opt.BootDelay)
	}

	go func() {
		timer := time.After(time.Duration(secs * float64(time.Second)))
		select {
		case <-timer:
		case <-vm.done: // destroyed before the timer ran out
		}
		vm.end()
		b.mu.Lock()
		delete(b.vms, spec.Name)
		waiters := b.wait[spec.Name]
		delete(b.wait, spec.Name)
		b.mu.Unlock()
		for _, ch := range waiters {
			ch <- b.opt.Exit
		}
	}()
	return backend.Instance{ExternalID: spec.Name, State: "running"}, nil
}

func (b *Backend) Wait(ctx context.Context, externalID string) (backend.ExitStatus, error) {
	b.mu.Lock()
	vm := b.vms[externalID]
	if vm == nil {
		b.mu.Unlock()
		// Already gone: the runner exited before anyone waited.
		return backend.ExitStatus{Code: 0}, nil
	}
	ch := make(chan backend.ExitStatus, 1)
	b.wait[externalID] = append(b.wait[externalID], ch)
	b.mu.Unlock()
	select {
	case st := <-ch:
		return st, nil
	case <-ctx.Done():
		return backend.ExitStatus{}, ctx.Err()
	}
}

func (b *Backend) Destroy(ctx context.Context, externalID string) error {
	b.mu.Lock()
	vm := b.vms[externalID]
	delete(b.vms, externalID)
	waiters := b.wait[externalID]
	delete(b.wait, externalID)
	b.mu.Unlock()
	if vm != nil {
		vm.end() // stops the run goroutine, which notifies no one: waiters are below
	}
	for _, ch := range waiters {
		ch <- backend.ExitStatus{Code: 0}
	}
	return nil
}

func (b *Backend) List(ctx context.Context) ([]backend.Instance, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]backend.Instance, 0, len(b.vms))
	for id := range b.vms {
		out = append(out, backend.Instance{ExternalID: id, State: "running"})
	}
	return out, nil
}

var _ backend.Backend = (*Backend)(nil)
