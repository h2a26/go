package edge

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
	"github.com/h2a26/go/internal/valkeyx/valkeytest"
)

func store(t *testing.T) (Store, string) {
	vk := valkeytest.Client(t)
	u := uuid.NewString()
	t.Cleanup(func() {
		vk.Do(context.Background(), vk.B().Del().Key(connKey(u), epochKey(u), seqKey(u), inboxKey(u), inboxMKey(u), inboxCKey(u),
			lastKey(u), wakeKey(u)).Build())
	})
	return Store{Client: vk}, u
}

func TestRegisterRefreshUnregister(t *testing.T) {
	s, u := store(t)
	ctx := context.Background()
	e1, prev, err := s.Register(ctx, u, Conn{Pod: "pod-a:9702", DeviceID: "d1", Proto: "h3", Since: time.Now()})
	if err != nil || prev.Pod != "" {
		t.Fatal(e1, prev, err)
	}
	e2, prev, err := s.Register(ctx, u, Conn{Pod: "pod-b:9702", DeviceID: "d1", Proto: "h2", Since: time.Now()})
	if err != nil || e2 <= e1 || prev.Pod != "pod-a:9702" || prev.Epoch != e1 {
		t.Fatalf("e2=%d prev=%+v err=%v", e2, prev, err)
	}
	c, ok, err := s.Conn(ctx, u)
	if err != nil || !ok || c.Pod != "pod-b:9702" || c.Epoch != e2 || c.Proto != "h2" {
		t.Fatalf("%+v %v %v", c, ok, err)
	}
	if ok, _ := s.Refresh(ctx, u, e1); ok {
		t.Fatal("old epoch refreshed")
	}
	if err := s.Unregister(ctx, u, e1); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.Conn(ctx, u); !ok {
		t.Fatal("old epoch unregistered the new stream")
	}
	if ok, err := s.Refresh(ctx, u, e2); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if err := s.Unregister(ctx, u, e2); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.Conn(ctx, u); ok {
		t.Fatal("still registered")
	}
}

func env(id string, seq uint64, exp time.Time) *devicev1.DeviceEnvelope {
	return &devicev1.DeviceEnvelope{MsgId: id, Seq: seq, Type: "T", ExpiresAtMs: exp.UnixMilli()}
}

func ids(es []*devicev1.DeviceEnvelope) []string {
	var out []string
	for _, e := range es {
		out = append(out, e.GetMsgId())
	}
	return out
}

func TestInbox(t *testing.T) {
	s, u := store(t)
	ctx := context.Background()
	now := time.Now()
	later := now.Add(time.Minute)
	for i, id := range []string{"a", "b", "c"} {
		seq, err := s.NextSeq(ctx, u)
		if err != nil || seq != uint64(i+1) {
			t.Fatal(seq, err)
		}
		if err := s.AddInbox(ctx, u, env(id, seq, later), ""); err != nil {
			t.Fatal(err)
		}
	}
	// A collapse key replaces the earlier envelope with that key.
	_ = s.AddInbox(ctx, u, env("trip-1", 4, later), "trip:1")
	_ = s.AddInbox(ctx, u, env("trip-2", 5, later), "trip:1")
	// Expired envelopes are not returned.
	_ = s.AddInbox(ctx, u, env("old", 6, now.Add(-time.Second)), "")

	got, err := s.Inbox(ctx, u, 1, now)
	if err != nil || len(got) != 3 || got[0].GetMsgId() != "b" || got[1].GetMsgId() != "c" || got[2].GetMsgId() != "trip-2" {
		t.Fatalf("%v %v", ids(got), err)
	}
	if in, _ := s.InInbox(ctx, u, "b"); !in {
		t.Fatal("b not in inbox")
	}
	removed, err := s.RemoveInbox(ctx, u, []string{"b", "nope"})
	if err != nil || len(removed) != 1 || removed[0].GetMsgId() != "b" {
		t.Fatalf("%v %v", ids(removed), err)
	}
	if in, _ := s.InInbox(ctx, u, "b"); in {
		t.Fatal("b still in inbox")
	}
	all, _ := s.All(ctx, u, now)
	if len(all) != 3 { // a, c, trip-2
		t.Fatalf("%v", ids(all))
	}
}

func TestInboxTrimsOldest(t *testing.T) {
	s, u := store(t)
	ctx := context.Background()
	exp := time.Now().Add(time.Minute)
	for i := range MaxInbox + 5 {
		_ = s.AddInbox(ctx, u, env(uuid.NewString(), uint64(i+1), exp), "")
	}
	all, _ := s.All(ctx, u, time.Now())
	if len(all) != MaxInbox || all[0].GetSeq() != 6 {
		t.Fatalf("len %d first seq %d", len(all), all[0].GetSeq())
	}
}

func TestLastAndWakeup(t *testing.T) {
	s, u := store(t)
	ctx := context.Background()
	now := time.Now()
	_ = s.SetLast(ctx, u, "pos:1", env("p1", 1, now.Add(10*time.Second)))
	_ = s.SetLast(ctx, u, "pos:1", env("p2", 2, now.Add(10*time.Second)))
	_ = s.SetLast(ctx, u, "pos:2", env("p3", 3, now.Add(-time.Second)))
	last, err := s.Last(ctx, u, now)
	if err != nil || len(last) != 1 || last[0].GetMsgId() != "p2" {
		t.Fatalf("%v %v", ids(last), err)
	}
	if ok, err := s.WakeupAllowed(ctx, u, time.Minute); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, _ := s.WakeupAllowed(ctx, u, time.Minute); ok {
		t.Fatal("second wake-up within the window allowed")
	}
}
