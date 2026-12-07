package srv

import (
	"context"
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ci/backend"
)

// An agent can only answer for its own backend's VMs.
func TestHubWaitersAreScopedToBackend(t *testing.T) {
	h := newAgentHub(nil)
	done := make(chan backend.Frame, 1)
	go func() {
		f, _ := h.Await(context.Background(), 1, "tci-9", "created", time.Second)
		done <- f
	}()
	time.Sleep(20 * time.Millisecond)
	if h.notifyWaiters(2, backend.Frame{Type: "created", ID: "tci-9", OK: true}) {
		t.Fatal("backend 2's agent answered for backend 1's VM")
	}
	if !h.notifyWaiters(1, backend.Frame{Type: "created", ID: "tci-9", OK: true}) {
		t.Fatal("the right agent's frame was not delivered")
	}
	if f := <-done; !f.OK {
		t.Fatalf("frame: %+v", f)
	}
}

// A frame that arrives before its waiter is replayed from the mailbox.
func TestHubMailbox(t *testing.T) {
	h := newAgentHub(nil)
	if h.notifyWaiters(1, backend.Frame{Type: "exited", ID: "tci-1", Code: 3}) {
		t.Fatal("no waiter yet")
	}
	f, err := h.Await(context.Background(), 1, "tci-1", "exited", time.Second)
	if err != nil || f.Code != 3 {
		t.Fatalf("mailbox replay: %+v %v", f, err)
	}
}
