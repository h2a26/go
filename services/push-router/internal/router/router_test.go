package router

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/clock"
	"github.com/h2a26/go/internal/edge"
)

type fakeEdge struct {
	mu      sync.Mutex
	seq     map[string]uint64
	inbox   map[string]map[string]*devicev1.DeviceEnvelope // user → msg_id
	collap  map[string]string                              // user|ck → msg_id
	last    map[string]*devicev1.DeviceEnvelope            // user|ck
	conn    map[string]edge.Conn
	wakeups map[string]bool
}

func newEdge() *fakeEdge {
	return &fakeEdge{seq: map[string]uint64{}, inbox: map[string]map[string]*devicev1.DeviceEnvelope{}, collap: map[string]string{},
		last: map[string]*devicev1.DeviceEnvelope{}, conn: map[string]edge.Conn{}, wakeups: map[string]bool{}}
}

func (f *fakeEdge) NextSeq(_ context.Context, u string) (uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seq[u]++
	return f.seq[u], nil
}

func (f *fakeEdge) AddInbox(_ context.Context, u string, e *devicev1.DeviceEnvelope, ck string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.inbox[u] == nil {
		f.inbox[u] = map[string]*devicev1.DeviceEnvelope{}
	}
	if ck != "" {
		delete(f.inbox[u], f.collap[u+"|"+ck])
		f.collap[u+"|"+ck] = e.GetMsgId()
	}
	f.inbox[u][e.GetMsgId()] = proto.Clone(e).(*devicev1.DeviceEnvelope)
	return nil
}

func (f *fakeEdge) SetLast(_ context.Context, u, ck string, e *devicev1.DeviceEnvelope) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.last[u+"|"+ck] = e
	return nil
}

func (f *fakeEdge) Conn(_ context.Context, u string) (edge.Conn, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.conn[u]
	return c, ok, nil
}

func (f *fakeEdge) InInbox(_ context.Context, u, id string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.inbox[u][id]
	return ok, nil
}

func (f *fakeEdge) WakeupAllowed(_ context.Context, u string, _ time.Duration) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.wakeups[u] {
		return false, nil
	}
	f.wakeups[u] = true
	return true, nil
}

func (f *fakeEdge) inboxIDs(u string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for id := range f.inbox[u] {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

// syncSender delivers at once and records what it sent.
type syncSender struct {
	mu        sync.Mutex
	sent      []*devicev1.Delivery
	pods      []string
	delivered bool
}

func (s *syncSender) Send(_ context.Context, pod string, d *devicev1.Delivery, done func(bool)) {
	s.mu.Lock()
	s.sent = append(s.sent, d)
	s.pods = append(s.pods, pod)
	ok := s.delivered
	s.mu.Unlock()
	done(ok)
}

type waker struct {
	mu    sync.Mutex
	calls []string
}

func (w *waker) Wakeup(_ context.Context, u, typ string, high bool) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	h := ""
	if high {
		h = "!"
	}
	w.calls = append(w.calls, u+":"+typ+h)
	return nil
}

func (w *waker) got() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.calls)
}

var t0 = time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)

type fixture struct {
	r      *Router
	e      *fakeEdge
	s      *syncSender
	w      *waker
	clk    *clock.Fake
	timers []func()
}

func setup() *fixture {
	f := &fixture{e: newEdge(), s: &syncSender{delivered: true}, w: &waker{}, clk: clock.NewFake(t0)}
	f.r = New(f.e, f.s, f.w, f.clk)
	f.r.After = func(_ time.Duration, fn func()) { f.timers = append(f.timers, fn) }
	return f
}

func offer(id string) *devicev1.OutboundMessage {
	b, _ := proto.Marshal(&devicev1.OfferCreated{OfferId: id, TripId: "t1"})
	return &devicev1.OutboundMessage{UserId: "drv", MustSee: true, Envelope: &devicev1.DeviceEnvelope{MsgId: "m-" + id,
		Type: "OfferCreated", ServerTimeMs: t0.UnixMilli(), ExpiresAtMs: t0.Add(25 * time.Second).UnixMilli(), RequiresAck: true, Payload: b}}
}

func TestRouteDeliversToRegisteredPodAndNumbers(t *testing.T) {
	f := setup()
	f.e.conn["drv"] = edge.Conn{Pod: "gw-1:9702", Epoch: 7}
	for _, id := range []string{"o1", "o2"} {
		if err := f.r.Route(context.Background(), offer(id)); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.s.sent) != 2 || f.s.pods[0] != "gw-1:9702" || f.s.sent[0].GetEpoch() != 7 ||
		f.s.sent[0].GetEnvelope().GetSeq() != 1 || f.s.sent[1].GetEnvelope().GetSeq() != 2 {
		t.Fatalf("%v %v", f.s.pods, f.s.sent)
	}
	if got := f.e.inboxIDs("drv"); !slices.Equal(got, []string{"m-o1", "m-o2"}) {
		t.Fatalf("inbox %v", got)
	}
	// Delivered offers are checked for an ack after AckWait; the app acked o1 only.
	if len(f.timers) != 2 {
		t.Fatalf("%d ack checks", len(f.timers))
	}
	delete(f.e.inbox["drv"], "m-o1")
	f.timers[0]()
	if len(f.w.got()) != 0 {
		t.Fatal("woke for an acked offer")
	}
	f.timers[1]()
	if got := f.w.got(); !slices.Equal(got, []string{"drv:OfferCreated!"}) {
		t.Fatalf("wakeups %v", got)
	}
}

func TestWithdrawalReplacesOffer(t *testing.T) {
	f := setup()
	_ = f.r.Route(context.Background(), offer("o1"))
	b, _ := proto.Marshal(&devicev1.OfferWithdrawn{OfferId: "o1", Reason: "EXPIRED"})
	_ = f.r.Route(context.Background(), &devicev1.OutboundMessage{UserId: "drv", MustSee: true, Envelope: &devicev1.DeviceEnvelope{
		MsgId: "w1", Type: "OfferWithdrawn", ServerTimeMs: t0.UnixMilli(), ExpiresAtMs: t0.Add(time.Hour).UnixMilli(), Payload: b}})
	if got := f.e.inboxIDs("drv"); !slices.Equal(got, []string{"w1"}) {
		t.Fatalf("inbox %v", got)
	}
	if exp := f.e.inbox["drv"]["w1"].GetExpiresAtMs(); exp != t0.Add(time.Minute).UnixMilli() {
		t.Fatalf("withdrawal TTL not capped: %d", exp)
	}
}

func trip(id, state string) *devicev1.OutboundMessage {
	b, _ := proto.Marshal(&tripv1.TripUpdated{TripId: "t1", State: state})
	return &devicev1.OutboundMessage{UserId: "rider", MustSee: true, Envelope: &devicev1.DeviceEnvelope{MsgId: id, Type: "TripUpdated",
		ServerTimeMs: t0.UnixMilli(), ExpiresAtMs: t0.Add(10 * time.Minute).UnixMilli(), RequiresAck: true, Payload: b}}
}

func TestOfflineUsersAreWokenByPolicyAndRateLimited(t *testing.T) {
	f := setup()
	ctx := context.Background()
	_ = f.r.Route(ctx, trip("a", "SEARCHING"))       // no wake-up for this state
	_ = f.r.Route(ctx, trip("b", "DRIVER_ASSIGNED")) // wake-up
	_ = f.r.Route(ctx, trip("c", "DRIVER_ARRIVED"))  // rate limited
	if got := f.w.got(); !slices.Equal(got, []string{"rider:TripUpdated"}) {
		t.Fatalf("wakeups %v", got)
	}
	if len(f.s.sent) != 0 {
		t.Fatal("sent to a user without a stream")
	}
	// TripUpdated collapses per trip: only the latest state waits in the inbox.
	if got := f.e.inboxIDs("rider"); !slices.Equal(got, []string{"c"}) {
		t.Fatalf("inbox %v", got)
	}
}

func TestNotDeliveredWakes(t *testing.T) {
	f := setup()
	f.s.delivered = false
	f.e.conn["drv"] = edge.Conn{Pod: "gw-1:9702", Epoch: 1}
	_ = f.r.Route(context.Background(), offer("o1"))
	if got := f.w.got(); !slices.Equal(got, []string{"drv:OfferCreated!"}) {
		t.Fatalf("wakeups %v", got)
	}
	if len(f.timers) != 0 {
		t.Fatal("ack check for an undelivered frame")
	}
}

func TestCollapsiblePositions(t *testing.T) {
	f := setup()
	f.e.conn["rider"] = edge.Conn{Pod: "gw-1:9702", Epoch: 1}
	for _, id := range []string{"p1", "p2"} {
		_ = f.r.Route(context.Background(), &devicev1.OutboundMessage{UserId: "rider", CollapseKey: "pos:t1",
			Envelope: &devicev1.DeviceEnvelope{MsgId: id, Type: "DriverPosition", ServerTimeMs: t0.UnixMilli()}})
	}
	if got := f.e.last["rider|pos:t1"].GetMsgId(); got != "p2" {
		t.Fatalf("last %q", got)
	}
	if len(f.e.inboxIDs("rider")) != 0 || len(f.timers) != 0 || len(f.w.got()) != 0 {
		t.Fatal("positions are not must-see")
	}
	if exp := f.s.sent[1].GetEnvelope().GetExpiresAtMs(); exp != t0.Add(10*time.Second).UnixMilli() {
		t.Fatalf("position TTL %d", exp)
	}
}

func TestExpiredAndInvalid(t *testing.T) {
	f := setup()
	m := offer("o1")
	m.Envelope.ExpiresAtMs = t0.Add(-time.Second).UnixMilli()
	if err := f.r.Route(context.Background(), m); err != nil || len(f.e.inboxIDs("drv")) != 0 {
		t.Fatal("expired message routed", err)
	}
	err := f.r.Route(context.Background(), &devicev1.OutboundMessage{UserId: "u"})
	if apperr.KindOf(err) != apperr.Invalid {
		t.Fatalf("got %v", err)
	}
}

// Batcher

type fakeGateways struct {
	mu    sync.Mutex
	calls map[string][][]string // pod → batches of msg ids
	fail  bool
	gate  chan struct{}
}

func (g *fakeGateways) Deliver(_ context.Context, pod string, ds []*devicev1.Delivery) ([]bool, error) {
	if g.gate != nil {
		<-g.gate
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	var ids []string
	for _, d := range ds {
		ids = append(ids, d.GetEnvelope().GetMsgId())
	}
	g.calls[pod] = append(g.calls[pod], ids)
	if g.fail {
		return nil, errors.New("down")
	}
	out := make([]bool, len(ds))
	for i := range out {
		out[i] = true
	}
	return out, nil
}

func TestBatcherBatchesPerPodInOrder(t *testing.T) {
	g := &fakeGateways{calls: map[string][][]string{}, gate: make(chan struct{})}
	b := &Batcher{Gateways: g, Linger: 20 * time.Millisecond}
	var wg sync.WaitGroup
	var mu sync.Mutex
	results := map[string]bool{}
	send := func(pod, id string) {
		wg.Add(1)
		b.Send(context.Background(), pod, &devicev1.Delivery{Envelope: &devicev1.DeviceEnvelope{MsgId: id}}, func(ok bool) {
			mu.Lock()
			results[id] = ok
			mu.Unlock()
			wg.Done()
		})
	}
	send("a", "1") // first batch: just "1", held at the gate
	time.Sleep(40 * time.Millisecond)
	for _, id := range []string{"2", "3", "4"} {
		send("a", id)
	}
	send("b", "x")
	close(g.gate)
	wg.Wait()
	if err := b.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := g.calls["a"]; len(got) != 2 || !slices.Equal(got[0], []string{"1"}) || !slices.Equal(got[1], []string{"2", "3", "4"}) {
		t.Fatalf("pod a batches %v", got)
	}
	if len(g.calls["b"]) != 1 || len(results) != 5 || !results["4"] || !results["x"] {
		t.Fatalf("%v %v", g.calls, results)
	}
	// Closed: further sends fail at once.
	done := make(chan bool, 1)
	b.Send(context.Background(), "a", &devicev1.Delivery{}, func(ok bool) { done <- ok })
	if <-done {
		t.Fatal("closed batcher delivered")
	}
}

func TestBatcherFailedRPCIsNotDelivered(t *testing.T) {
	g := &fakeGateways{calls: map[string][][]string{}, fail: true}
	b := &Batcher{Gateways: g}
	done := make(chan bool, 1)
	b.Send(context.Background(), "a", &devicev1.Delivery{Envelope: &devicev1.DeviceEnvelope{MsgId: "1"}}, func(ok bool) { done <- ok })
	if <-done {
		t.Fatal("failed RPC counted as delivered")
	}
	_ = b.Close(context.Background())
}
