package srv

import (
	"context"
	"net"
	"net/http"
	"testing"
	"time"
)

// A stop signal ends the process: Serve returns instead of answering
// requests with no scheduler behind it.
func TestServeStopsWithContext(t *testing.T) {
	env := newTestEnv(t)
	env.Stop() // Serve starts the scheduler itself
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	done := make(chan error, 1)
	go func() { done <- env.Serve(ctx, addr) }()
	up := false
	for range 100 {
		if res, err := http.Get("http://" + addr + "/"); err == nil {
			_ = res.Body.Close()
			up = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !up {
		t.Fatal("never answered")
	}
	stop()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(7 * time.Second):
		t.Fatal("still serving after the stop signal")
	}
}
