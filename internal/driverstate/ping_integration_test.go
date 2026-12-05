package driverstate_test

import (
	"context"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/google/uuid"
	"pgregory.net/rapid"

	"github.com/h2a26/go/internal/driverstate"
	"github.com/h2a26/go/internal/valkeyx/valkeytest"
)

func ping(id string, seq uint64, lat, lng int32, at time.Time, cell string) driverstate.Ping {
	return driverstate.Ping{DriverID: id, DeviceID: "dev-1", Seq: seq, LatE7: lat, LngE7: lng, AccuracyM: 8,
		Received: at, Recorded: at, Cell9: cell}
}

func members(t *testing.T, s driverstate.Store, cell string) []string {
	t.Helper()
	m, err := s.Client.Do(context.Background(), s.Client.B().Zrange().Key(driverstate.CellKey(cell)).Min("0").Max("-1").Build()).AsStrSlice()
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// Missing hash → created unknown; newer seq moves cells; stale seq changes nothing.
func TestPingUpdate(t *testing.T) {
	s := driverstate.Store{Client: valkeytest.Client(t)}
	ctx := context.Background()
	l := driverstate.DefaultPingLimits()
	id := uuid.NewString()
	cellA, cellB := "t-"+uuid.NewString(), "t-"+uuid.NewString()
	t0 := time.Now()

	r, err := s.IndexPing(ctx, ping(id, 10, 31579000, 1017116000, t0, cellA), l, false)
	if err != nil || r.Status != driverstate.PingNew || r.OldCell != "" || r.Suspect != "" {
		t.Fatalf("first ping: %+v %v", r, err)
	}
	ps, _ := s.Positions(ctx, []string{id})
	if p := ps[0]; p.State != driverstate.Unknown || !p.HasPosition() || p.Seq != 10 || p.Cell9 != cellA || p.Ver != 0 {
		t.Fatalf("after first ping: %+v", p)
	}
	if ttl, _ := s.Client.Do(ctx, s.Client.B().Pttl().Key(driverstate.Key(id)).Build()).AsInt64(); ttl <= 0 || ttl > l.TTL.Milliseconds() {
		t.Fatalf("ttl %d", ttl)
	}

	r, _ = s.IndexPing(ctx, ping(id, 11, 31579100, 1017116000, t0.Add(4*time.Second), cellB), l, true)
	if r.Status != driverstate.PingOK || r.OldCell != cellA {
		t.Fatalf("move: %+v", r)
	}
	if m := members(t, s, cellA); len(m) != 0 {
		t.Fatalf("old cell still has %v", m)
	}
	if m := members(t, s, cellB); len(m) != 1 || m[0] != id {
		t.Fatalf("new cell %v", m)
	}

	// Older and equal seqs are stale: no move back.
	for _, seq := range []uint64{11, 9} {
		r, _ = s.IndexPing(ctx, ping(id, seq, 31570000, 1017100000, t0.Add(8*time.Second), cellA), l, false)
		if r.Status != driverstate.PingStale {
			t.Fatalf("seq %d: %+v", seq, r)
		}
	}
	ps, _ = s.Positions(ctx, []string{id})
	if ps[0].Seq != 11 || ps[0].Cell9 != cellB || len(members(t, s, cellA)) != 0 {
		t.Fatalf("stale ping moved the index: %+v", ps[0])
	}

	// A state set by driver-supply survives pings.
	if r, _ := s.CAS(ctx, id, driverstate.CAS{From: []driverstate.State{driverstate.Unknown}, To: driverstate.Available}); !r.OK {
		t.Fatalf("cas: %+v", r)
	}
	if _, err := s.IndexPing(ctx, ping(id, 12, 31579200, 1017116000, t0.Add(12*time.Second), cellB), l, false); err != nil {
		t.Fatal(err)
	}
	if ps, _ = s.Positions(ctx, []string{id}); ps[0].State != driverstate.Available || ps[0].Ver != 1 {
		t.Fatalf("ping touched state: %+v", ps[0])
	}
}

// A new device's seq restarts: it wins only with a newer receive time.
func TestPingDeviceChange(t *testing.T) {
	s := driverstate.Store{Client: valkeytest.Client(t)}
	ctx := context.Background()
	l := driverstate.DefaultPingLimits()
	id, cell := uuid.NewString(), "t-"+uuid.NewString()
	t0 := time.Now()
	if _, err := s.IndexPing(ctx, ping(id, 500, 31579000, 1017116000, t0, cell), l, false); err != nil {
		t.Fatal(err)
	}
	p2 := ping(id, 1, 31579000, 1017116000, t0.Add(-time.Second), cell)
	p2.DeviceID = "dev-2"
	if r, _ := s.IndexPing(ctx, p2, l, false); r.Status != driverstate.PingStale {
		t.Fatalf("older ping from a new device: %+v", r)
	}
	p2.Received, p2.Recorded = t0.Add(time.Second), t0.Add(time.Second)
	if r, _ := s.IndexPing(ctx, p2, l, false); r.Status != driverstate.PingOK {
		t.Fatalf("newer ping from a new device: %+v", r)
	}
	p3 := ping(id, 2, 31579000, 1017116000, t0.Add(2*time.Second), cell)
	p3.DeviceID = "dev-2"
	if r, _ := s.IndexPing(ctx, p3, l, false); r.Status != driverstate.PingOK {
		t.Fatalf("next seq on the new device: %+v", r)
	}
}

// Mock locations and impossible jumps flag the driver suspect for SuspectHold.
func TestPingSuspect(t *testing.T) {
	s := driverstate.Store{Client: valkeytest.Client(t)}
	ctx := context.Background()
	l := driverstate.DefaultPingLimits()
	id, cell := uuid.NewString(), "t-"+uuid.NewString()
	t0 := time.Now()
	if _, err := s.IndexPing(ctx, ping(id, 1, 31579000, 1017116000, t0, cell), l, false); err != nil {
		t.Fatal(err)
	}
	// 60 m in 4 s (54 km/h): fine.
	if r, _ := s.IndexPing(ctx, ping(id, 2, 31584400, 1017116000, t0.Add(4*time.Second), cell), l, false); r.Suspect != "" {
		t.Fatalf("normal speed flagged: %+v", r)
	}
	// 5 km in 4 s: suspect.
	r, _ := s.IndexPing(ctx, ping(id, 3, 32034400, 1017116000, t0.Add(8*time.Second), cell), l, false)
	if r.Suspect != "speed" {
		t.Fatalf("jump not flagged: %+v", r)
	}
	ps, _ := s.Positions(ctx, []string{id})
	if want := t0.Add(8 * time.Second).Add(l.SuspectHold); ps[0].SuspectUntil.UnixMilli() != want.UnixMilli() {
		t.Fatalf("suspect until %v, want %v", ps[0].SuspectUntil, want)
	}
	// The flag holds after a normal ping (a spoof does not clear itself).
	if _, err := s.IndexPing(ctx, ping(id, 4, 32034400, 1017116000, t0.Add(12*time.Second), cell), l, false); err != nil {
		t.Fatal(err)
	}
	if ps, _ = s.Positions(ctx, []string{id}); !ps[0].SuspectUntil.After(t0.Add(time.Minute)) {
		t.Fatalf("suspect cleared: %+v", ps[0])
	}
	m := ping(id, 5, 32034400, 1017116000, t0.Add(16*time.Second), cell)
	m.Mock = true
	if r, _ := s.IndexPing(ctx, m, l, false); r.Suspect != "mock" {
		t.Fatalf("mock not flagged: %+v", r)
	}
}

// Replayed, reordered and duplicated pings: the index ends at the highest seq and the
// driver is in exactly that point's cell (TSD §11, NFR invariant 6).
func TestPingReplayNeverMovesBackwards(t *testing.T) {
	s := driverstate.Store{Client: valkeytest.Client(t)}
	ctx := context.Background()
	l := driverstate.DefaultPingLimits()
	rapid.Check(t, func(rt *rapid.T) {
		id := uuid.NewString()
		n := rapid.IntRange(1, 30).Draw(rt, "n")
		cells := make([]string, n+1)
		for i := range cells {
			cells[i] = "t-" + uuid.NewString()
		}
		order := rapid.Permutation(func() []int {
			o := make([]int, n)
			for i := range o {
				o[i] = i + 1
			}
			return o
		}()).Draw(rt, "order")
		dups := rapid.SliceOfN(rapid.IntRange(1, n), 0, 10).Draw(rt, "dups")
		t0 := time.Now()
		for _, seq := range append(order, dups...) {
			p := ping(id, uint64(seq), 31579000+int32(seq)*100, 1017116000, t0.Add(time.Duration(seq)*time.Second), cells[seq])
			if _, err := s.IndexPing(ctx, p, l, rand.IntN(4) == 0); err != nil {
				rt.Fatal(err)
			}
		}
		ps, _ := s.Positions(ctx, []string{id})
		if ps[0].Seq != uint64(n) || ps[0].Cell9 != cells[n] {
			rt.Fatalf("ended at seq %d cell %s, want %d", ps[0].Seq, ps[0].Cell9, n)
		}
		for seq := 1; seq < n; seq++ {
			for _, m := range members(t, s, cells[seq]) {
				if m == id {
					// Each indexed ping removes the driver from the cell the hash held; a
					// stale ping never adds one. So no earlier cell keeps the driver.
					rt.Fatalf("driver still in cell of seq %d", seq)
				}
			}
		}
	})
}

// state_force writes only over the version it read, and creates when asked.
func TestForce(t *testing.T) {
	s := driverstate.Store{Client: valkeytest.Client(t)}
	ctx := context.Background()
	id := uuid.NewString()
	if r, _ := s.Force(ctx, id, 0, driverstate.CAS{To: driverstate.Offline}); r.OK || r.State != driverstate.Missing {
		t.Fatalf("missing without create: %+v", r)
	}
	r, err := s.Force(ctx, id, 0, driverstate.CAS{To: driverstate.OnTrip, CreateTTL: time.Minute, Attrs: driverstate.Attrs{TierMask: ptr(uint32(1))}})
	if err != nil || !r.OK || r.State != driverstate.OnTrip || r.Ver != 1 {
		t.Fatalf("create: %+v %v", r, err)
	}
	if r, _ := s.Force(ctx, id, 0, driverstate.CAS{To: driverstate.Available}); r.OK || r.State != driverstate.OnTrip || r.Ver != 1 {
		t.Fatalf("stale version: %+v", r)
	}
	r, _ = s.Force(ctx, id, 1, driverstate.CAS{To: driverstate.Available, HonourPendingOffline: true, Attrs: driverstate.Attrs{PendingOffline: ptr(true)}})
	if !r.OK || r.State != driverstate.Offline || r.Ver != 2 {
		t.Fatalf("pending offline honoured: %+v", r)
	}
	snap, _ := s.Get(ctx, id)
	if snap.PendingOffline || snap.TierMask != 1 {
		t.Fatalf("snapshot: %+v", snap)
	}
}
