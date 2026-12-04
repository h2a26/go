package hub

import (
	"testing"
	"time"

	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
)

func closed(t *testing.T, s *Stream) Closed {
	t.Helper()
	select {
	case c := <-s.Done:
		return c
	default:
		t.Fatal("stream not closed")
		return Closed{}
	}
}

func open(t *testing.T, s *Stream) {
	t.Helper()
	select {
	case c := <-s.Done:
		t.Fatalf("stream closed: %+v", c)
	default:
	}
}

func TestAddReplacesOlderAndRefusesStale(t *testing.T) {
	h := New()
	s1, ok := h.Add("u", "s", 1)
	if !ok {
		t.Fatal("first add refused")
	}
	s2, ok := h.Add("u", "s", 2)
	if !ok {
		t.Fatal("newer add refused")
	}
	if c := closed(t, s1); c.Reason != ReasonReplaced {
		t.Fatalf("reason %q", c.Reason)
	}
	if _, ok := h.Add("u", "s", 1); ok {
		t.Fatal("older epoch took over a newer stream")
	}
	open(t, s2)
	h.Remove(s1) // late cleanup of the replaced stream must not drop the new one
	if h.Len() != 1 {
		t.Fatalf("len %d", h.Len())
	}
	h.Remove(s2)
	if h.Len() != 0 {
		t.Fatalf("len %d", h.Len())
	}
}

func TestDeliverChecksEpochAndClosesSlowStreams(t *testing.T) {
	h := New()
	s, _ := h.Add("u", "s", 5)
	if h.Deliver("u", 4, &devicev1.DeviceEnvelope{}) {
		t.Fatal("delivered to the wrong epoch")
	}
	if h.Deliver("other", 0, &devicev1.DeviceEnvelope{}) {
		t.Fatal("delivered without a stream")
	}
	for i := range Buffer {
		if !h.Deliver("u", 5, &devicev1.DeviceEnvelope{Seq: uint64(i)}) {
			t.Fatalf("frame %d refused", i)
		}
	}
	if h.Deliver("u", 5, &devicev1.DeviceEnvelope{}) {
		t.Fatal("full buffer accepted a frame")
	}
	if c := closed(t, s); c.Reason != ReasonSlow {
		t.Fatalf("reason %q", c.Reason)
	}
}

func TestDisconnectRevokeDrain(t *testing.T) {
	h := New()
	s, _ := h.Add("u", "sid-1", 3)
	if h.Disconnect("u", 3, ReasonReplaced) {
		t.Fatal("disconnected by a same-epoch request")
	}
	if h.Revoke("u", "sid-2") {
		t.Fatal("revoked by another session")
	}
	open(t, s)
	if !h.Revoke("u", "sid-1") || closed(t, s).Reason != ReasonRevoked {
		t.Fatal("not revoked")
	}
	h.Remove(s)

	a, _ := h.Add("a", "", 1)
	b, _ := h.Add("b", "", 1)
	if n := h.Drain(time.Second); n != 2 {
		t.Fatalf("drained %d", n)
	}
	for _, s := range []*Stream{a, b} {
		c := closed(t, s)
		if c.Reason != ReasonDrain || c.ReconnectAfter < 0 || c.ReconnectAfter >= time.Second {
			t.Fatalf("%+v", c)
		}
	}
	if _, ok := h.Add("c", "", 1); ok {
		t.Fatal("draining hub took a stream")
	}
}
