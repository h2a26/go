package driverstate_test

import (
	"context"
	"github.com/h2a26/go/internal/svctypes"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/h2a26/go/internal/driverstate"
	"github.com/h2a26/go/internal/valkeyx/valkeytest"
)

func ptr[T any](v T) *T { return &v }

func TestOnlineOfferPendingOffline(t *testing.T) {
	s := driverstate.Store{Client: valkeytest.Client(t)}
	ctx := context.Background()
	id := uuid.NewString()

	// A driver with no hash cannot be offered.
	if r, _ := s.CAS(ctx, id, driverstate.CAS{From: []driverstate.State{driverstate.Available}, To: driverstate.Offered}); r.OK || r.State != driverstate.Missing {
		t.Fatalf("offer to missing driver: %+v", r)
	}
	if ok, _ := s.SetAttrs(ctx, id, driverstate.Attrs{CashOK: ptr(true)}); ok {
		t.Fatal("set_attrs created a hash")
	}
	r, err := s.CAS(ctx, id, driverstate.CAS{From: []driverstate.State{driverstate.Offline}, To: driverstate.Available,
		CreateTTL: time.Minute, Attrs: driverstate.Attrs{TierMask: ptr(svctypes.Default().Mask("car", "car_xl")), CashOK: ptr(true), PendingOffline: ptr(false)}})
	if err != nil || !r.OK || r.State != driverstate.Available || r.Ver != 1 {
		t.Fatalf("go online: %+v %v", r, err)
	}
	snap, _ := s.Get(ctx, id)
	if snap.State != driverstate.Available || !svctypes.Default().Has(snap.TierMask, "car_xl") || svctypes.Default().Has(snap.TierMask, "car_plus") || !snap.CashOK {
		t.Fatalf("snapshot: %+v", snap)
	}
	// A stale version loses.
	if r, _ := s.CAS(ctx, id, driverstate.CAS{From: []driverstate.State{driverstate.Available}, To: driverstate.Offered, Ver: 7}); r.OK || r.Ver != 1 {
		t.Fatalf("stale version: %+v", r)
	}
	if r, _ := s.CAS(ctx, id, driverstate.CAS{From: []driverstate.State{driverstate.Available}, To: driverstate.Offered, Ver: 1}); !r.OK {
		t.Fatalf("offer: %+v", r)
	}
	// Going offline while offered is deferred; releasing the offer then lands offline.
	if ok, _ := s.SetAttrs(ctx, id, driverstate.Attrs{PendingOffline: ptr(true)}); !ok {
		t.Fatal("set pending_offline")
	}
	r, _ = s.CAS(ctx, id, driverstate.CAS{From: []driverstate.State{driverstate.Offered}, To: driverstate.Available, HonourPendingOffline: true})
	if !r.OK || r.State != driverstate.Offline {
		t.Fatalf("release with pending offline: %+v", r)
	}
	if snap, _ := s.Get(ctx, id); snap.PendingOffline {
		t.Fatal("pending_offline not cleared")
	}
}

// Of many concurrent offers to one available driver, exactly one wins (dispatch L1).
func TestConcurrentOffersOneWins(t *testing.T) {
	s := driverstate.Store{Client: valkeytest.Client(t)}
	ctx := context.Background()
	id := uuid.NewString()
	if _, err := s.CAS(ctx, id, driverstate.CAS{From: []driverstate.State{driverstate.Offline}, To: driverstate.Available, CreateTTL: time.Minute}); err != nil {
		t.Fatal(err)
	}
	var wins atomic.Int32
	var wg sync.WaitGroup
	for range 100 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if r, err := s.CAS(ctx, id, driverstate.CAS{From: []driverstate.State{driverstate.Available}, To: driverstate.Offered}); err == nil && r.OK {
				wins.Add(1)
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("winners = %d, want 1", wins.Load())
	}
}

func TestGetManyMissing(t *testing.T) {
	s := driverstate.Store{Client: valkeytest.Client(t)}
	ss, err := s.GetMany(context.Background(), []string{uuid.NewString(), uuid.NewString()})
	if err != nil || len(ss) != 2 || ss[0].State != driverstate.Missing {
		t.Fatalf("%+v %v", ss, err)
	}
}

// An offer lock lapses after its TTL (ADR-0004): readers and writers see the driver as
// available, at the same version, so a dispatcher that died never strands them.
func TestOfferLockLapses(t *testing.T) {
	s := driverstate.Store{Client: valkeytest.Client(t)}
	ctx := context.Background()
	id := uuid.NewString()
	t0 := time.Now()
	r, _ := s.CAS(ctx, id, driverstate.CAS{From: []driverstate.State{driverstate.Offline}, To: driverstate.Available, CreateTTL: time.Minute})
	if snap, _ := s.Get(ctx, id); snap.StateAt.Before(t0.Add(-time.Second)) || snap.StateAt.After(time.Now().Add(time.Second)) {
		t.Fatalf("state_at %v", snap.StateAt)
	}
	r, _ = s.CAS(ctx, id, driverstate.CAS{From: []driverstate.State{driverstate.Available}, To: driverstate.Offered, Ver: r.Ver,
		OfferTTL: 300 * time.Millisecond})
	if !r.OK {
		t.Fatalf("offer: %+v", r)
	}
	if snap, _ := s.Get(ctx, id); snap.State != driverstate.Offered {
		t.Fatalf("within the lock: %s", snap.State)
	}
	if again, _ := s.CAS(ctx, id, driverstate.CAS{From: []driverstate.State{driverstate.Available}, To: driverstate.Offered}); again.OK {
		t.Fatal("second offer within the lock")
	}
	time.Sleep(400 * time.Millisecond)
	snap, _ := s.Get(ctx, id)
	pos, _ := s.Positions(ctx, []string{id})
	if snap.State != driverstate.Available || pos[0].State != driverstate.Available || snap.Ver != r.Ver {
		t.Fatalf("after the lock: %s %s ver %d", snap.State, pos[0].State, snap.Ver)
	}
	// The old lock's release still works at its version; a new offer works too.
	if rel, _ := s.CAS(ctx, id, driverstate.CAS{From: []driverstate.State{driverstate.Offered, driverstate.Available},
		To: driverstate.Available, Ver: r.Ver}); !rel.OK {
		t.Fatalf("release of a lapsed lock: %+v", rel)
	}
	if again, _ := s.CAS(ctx, id, driverstate.CAS{From: []driverstate.State{driverstate.Available}, To: driverstate.Offered, OfferTTL: time.Minute}); !again.OK {
		t.Fatalf("new offer: %+v", again)
	}
}
