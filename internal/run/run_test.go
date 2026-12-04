package run

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"
)

func TestShutdownOrderAndReadiness(t *testing.T) {
	l := New(time.Second)
	srv, ln, err := l.AdminServer("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l.Go("admin", func(context.Context) error { return srv.Serve(ln) })
	var mu sync.Mutex
	var order []string
	note := func(s string) { mu.Lock(); order = append(order, s); mu.Unlock() }
	l.Go("consumer", func(ctx context.Context) error { <-ctx.Done(); note("task exits"); return ctx.Err() })
	for _, s := range []string{"stop consuming", "drain rpc", "close pool"} {
		l.OnStop(s, func(context.Context) error { note(s); return nil })
	}
	l.OnStop("admin", srv.Shutdown)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- l.Run(ctx) }()
	url := "http://" + ln.Addr().String() + "/readyz"
	deadline := time.Now().Add(2 * time.Second)
	for {
		r, err := http.Get(url)
		if err == nil && r.StatusCode == http.StatusOK {
			r.Body.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("never ready")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if want := []string{"stop consuming", "drain rpc", "close pool", "task exits"}; !slices.Equal(order, want) {
		t.Fatalf("order %v", order)
	}
	if l.Ready() {
		t.Fatal("still ready after shutdown")
	}
}

func TestTaskFailureStopsService(t *testing.T) {
	l := New(time.Second)
	boom := errors.New("kafka unreachable")
	l.Go("consumer", func(context.Context) error { return boom })
	if err := l.Run(context.Background()); !errors.Is(err, boom) {
		t.Fatalf("got %v", err)
	}
}
