package valkey

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/h2a26/go/internal/driverstate"
	"github.com/h2a26/go/internal/valkeyx/valkeytest"
)

func TestOfferLock(t *testing.T) {
	vk := valkeytest.Client(t)
	ctx := context.Background()
	states := driverstate.Store{Client: vk}
	d := uuid.NewString()
	t.Cleanup(func() { vk.Do(ctx, vk.B().Del().Key(driverstate.Key(d), timeoutsKey(d)).Build()) })
	r, err := states.CAS(ctx, d, driverstate.CAS{From: []driverstate.State{driverstate.Offline}, To: driverstate.Available,
		CreateTTL: time.Minute})
	if err != nil || !r.OK {
		t.Fatal(r, err)
	}
	l := Locks{States: states}

	if _, ok, err := l.Lock(ctx, d, r.Ver+1, time.Minute); err != nil || ok {
		t.Fatalf("stale version locked: %v %v", ok, err)
	}
	v1, ok, err := l.Lock(ctx, d, r.Ver, time.Minute)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if _, ok, _ := l.Lock(ctx, d, v1, time.Minute); ok {
		t.Fatal("an offered driver was locked again")
	}
	if err := l.Release(ctx, d, v1); err != nil {
		t.Fatal(err)
	}
	s, _ := states.Get(ctx, d)
	if s.State != driverstate.Available {
		t.Fatalf("after release: %s", s.State)
	}
	// A release with an old version (the driver moved on) changes nothing.
	v2, _, _ := l.Lock(ctx, d, s.Ver, time.Minute)
	if err := l.Release(ctx, d, v1); err != nil {
		t.Fatal(err)
	}
	if s, _ := states.Get(ctx, d); s.State != driverstate.Offered || s.Ver != v2 {
		t.Fatalf("old release moved the driver: %s %d", s.State, s.Ver)
	}
	_ = l.Release(ctx, d, v2)

	// A lock whose dispatcher died lapses after its TTL.
	s, _ = states.Get(ctx, d)
	v3, ok, _ := l.Lock(ctx, d, s.Ver, 50*time.Millisecond)
	if !ok {
		t.Fatal("lock")
	}
	time.Sleep(120 * time.Millisecond)
	if _, ok, err := l.Lock(ctx, d, v3, time.Minute); err != nil || !ok {
		t.Fatalf("lapsed lock still held: %v %v", ok, err)
	}

	to := Timeouts{Client: vk}
	for want := 1; want <= 3; want++ {
		if n, err := to.Incr(ctx, d); err != nil || n != want {
			t.Fatalf("incr = %d %v", n, err)
		}
	}
	if err := to.Reset(ctx, d); err != nil {
		t.Fatal(err)
	}
	if n, _ := to.Incr(ctx, d); n != 1 {
		t.Fatalf("after reset = %d", n)
	}
}
