package deviceapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/golang-jwt/jwt/v5"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"google.golang.org/protobuf/proto"

	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
	"github.com/h2a26/go/gen/rh/device/v1/devicev1connect"
	locationv1 "github.com/h2a26/go/gen/rh/location/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/authn"
	"github.com/h2a26/go/internal/clock"
	"github.com/h2a26/go/internal/edge"
	"github.com/h2a26/go/services/device-gateway/internal/hub"
)

type verifier map[string]*authn.Claims

func (v verifier) Verify(_ context.Context, tok string, _ bool) (*authn.Claims, error) {
	if c, ok := v[tok]; ok {
		return c, nil
	}
	return nil, apperr.New(apperr.Unauthenticated, authn.ReasonTokenInvalid, "bad token")
}

type fakeEdge struct {
	mu    sync.Mutex
	epoch uint64
	conn  map[string]edge.Conn
	inbox map[string][]*devicev1.DeviceEnvelope
	last  map[string][]*devicev1.DeviceEnvelope
}

func (f *fakeEdge) Register(_ context.Context, u string, c edge.Conn) (uint64, edge.Conn, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.epoch++
	prev := f.conn[u]
	c.Epoch = f.epoch
	f.conn[u] = c
	return f.epoch, prev, nil
}

func (f *fakeEdge) Refresh(_ context.Context, u string, epoch uint64) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.conn[u].Epoch == epoch, nil
}

func (f *fakeEdge) Unregister(_ context.Context, u string, epoch uint64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.conn[u].Epoch == epoch {
		delete(f.conn, u)
	}
	return nil
}

func (f *fakeEdge) Inbox(_ context.Context, u string, after uint64, _ time.Time) ([]*devicev1.DeviceEnvelope, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*devicev1.DeviceEnvelope
	for _, e := range f.inbox[u] {
		if e.GetSeq() > after {
			out = append(out, e)
		}
	}
	return out, nil
}

func (f *fakeEdge) Last(_ context.Context, u string, _ time.Time) ([]*devicev1.DeviceEnvelope, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.last[u]), nil
}

func (f *fakeEdge) RemoveInbox(_ context.Context, u string, ids []string) ([]*devicev1.DeviceEnvelope, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var removed []*devicev1.DeviceEnvelope
	f.inbox[u] = slices.DeleteFunc(f.inbox[u], func(e *devicev1.DeviceEnvelope) bool {
		if slices.Contains(ids, e.GetMsgId()) {
			removed = append(removed, e)
			return true
		}
		return false
	})
	return removed, nil
}

type pings struct {
	mu    sync.Mutex
	got   [][]uint64
	limit int // produce at most this many (-1: all)
	err   error
}

func (p *pings) Produce(_ context.Context, ps []*locationv1.LocationPing) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var seqs []uint64
	for _, x := range ps {
		seqs = append(seqs, x.GetPoint().GetSeq())
	}
	p.got = append(p.got, seqs)
	if p.limit >= 0 && p.limit < len(ps) {
		return p.limit, p.err
	}
	return len(ps), nil
}

type acks struct {
	mu  sync.Mutex
	got []*devicev1.DeliveryAcked
}

func (a *acks) DeliveryAcked(_ context.Context, x *devicev1.DeliveryAcked) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.got = append(a.got, x)
	return nil
}

type peers struct{}

func (peers) Disconnect(context.Context, string, string, uint64) error { return nil }

type views struct {
	trip    *devicev1.TripView
	tripErr error
	offer   *devicev1.ActiveOffer
	online  bool
}

func (v views) ActiveTrip(context.Context, string) (*devicev1.TripView, error) {
	return v.trip, v.tripErr
}
func (v views) ActiveOffer(context.Context, string) (*devicev1.ActiveOffer, error) {
	return v.offer, nil
}
func (v views) Online(context.Context, string) (bool, error) { return v.online, nil }

type fixture struct {
	srv    *Server
	hub    *hub.Hub
	edge   *fakeEdge
	pings  *pings
	acks   *acks
	client devicev1connect.DeviceServiceClient
}

func setup(t *testing.T, v views) *fixture {
	t.Helper()
	f := &fixture{hub: hub.New(), edge: &fakeEdge{conn: map[string]edge.Conn{}, inbox: map[string][]*devicev1.DeviceEnvelope{},
		last: map[string][]*devicev1.DeviceEnvelope{}}, pings: &pings{limit: -1}, acks: &acks{}}
	exp := jwt.NewNumericDate(time.Now().Add(time.Hour))
	claims := func(sub, role, sid, dev string) *authn.Claims {
		return &authn.Claims{RegisteredClaims: jwt.RegisteredClaims{Subject: sub, ExpiresAt: exp}, Role: role, SID: sid, DeviceID: dev}
	}
	f.srv = New(Config{Pod: "gw-test"}, Deps{
		Verifier: verifier{
			"drv":   claims("driver-1", RoleDriver, "s1", "dev-1"),
			"rider": claims("rider-1", RoleRider, "s2", "dev-2"),
		},
		Edge: f.edge, Hub: f.hub, Pings: f.pings, Acks: f.acks, Peers: peers{}, Views: v,
	})
	mux := http.NewServeMux()
	mux.Handle(f.srv.Handler())
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	f.client = devicev1connect.NewDeviceServiceClient(ts.Client(), ts.URL)
	return f
}

func req[T any](tok string, m *T) *connect.Request[T] {
	r := connect.NewRequest(m)
	r.Header().Set("Authorization", "Bearer "+tok)
	return r
}

const kl = 31390000 // KL, e7

func pt(seq uint64) *devicev1.LocationPoint {
	return &devicev1.LocationPoint{Seq: seq, LatE7: kl, LngE7: 1016869000}
}

func TestReportLocations(t *testing.T) {
	f := setup(t, views{})
	ctx := context.Background()
	if _, err := f.client.ReportLocations(ctx, req("rider", &devicev1.ReportLocationsRequest{Points: []*devicev1.LocationPoint{pt(1)}})); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("rider: %v", err)
	}
	if _, err := f.client.ReportLocations(ctx, req("nope", &devicev1.ReportLocationsRequest{Points: []*devicev1.LocationPoint{pt(1)}})); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Fatalf("bad token: %v", err)
	}
	// Out of order, a duplicate, and a point in London (acked, not produced).
	london := &devicev1.LocationPoint{Seq: 4, LatE7: 515000000, LngE7: -1000000}
	res, err := f.client.ReportLocations(ctx, req("drv", &devicev1.ReportLocationsRequest{Points: []*devicev1.LocationPoint{pt(3), pt(1), pt(2), pt(2), london, pt(5)}}))
	if err != nil || res.Msg.GetAckedUpToSeq() != 5 || res.Msg.GetNextIntervalMs() != 4000 {
		t.Fatal(res, err)
	}
	if !slices.Equal(f.pings.got[0], []uint64{1, 2, 3, 5}) {
		t.Fatalf("produced %v", f.pings.got)
	}
	// Repeats are dropped.
	res, _ = f.client.ReportLocations(ctx, req("drv", &devicev1.ReportLocationsRequest{Points: []*devicev1.LocationPoint{pt(5), pt(6)}}))
	if res.Msg.GetAckedUpToSeq() != 6 || !slices.Equal(f.pings.got[1], []uint64{6}) {
		t.Fatal(res.Msg, f.pings.got)
	}
	// Only a prefix is durable: ack up to it.
	f.pings.limit, f.pings.err = 1, errors.New("broker down")
	res, err = f.client.ReportLocations(ctx, req("drv", &devicev1.ReportLocationsRequest{Points: []*devicev1.LocationPoint{pt(7), pt(8)}}))
	if err != nil || res.Msg.GetAckedUpToSeq() != 7 {
		t.Fatal(res, err)
	}
	// Nothing durable: UNAVAILABLE, the app keeps the points.
	f.pings.limit = 0
	if _, err := f.client.ReportLocations(ctx, req("drv", &devicev1.ReportLocationsRequest{Points: []*devicev1.LocationPoint{pt(8)}})); connect.CodeOf(err) != connect.CodeUnavailable {
		t.Fatalf("got %v", err)
	}
	// On a trip the interval drops to 2 s.
	f.pings.limit = -1
	b, _ := proto.Marshal(&tripv1.TripUpdated{TripId: "t1", State: "DRIVER_ASSIGNED"})
	f.srv.Observe("driver-1", &devicev1.DeviceEnvelope{Type: "TripUpdated", Payload: b})
	res, _ = f.client.ReportLocations(ctx, req("drv", &devicev1.ReportLocationsRequest{Points: []*devicev1.LocationPoint{pt(9)}}))
	if res.Msg.GetNextIntervalMs() != 2000 {
		t.Fatal(res.Msg)
	}
}

func offerEnv(seq uint64, offer string) *devicev1.DeviceEnvelope {
	b, _ := proto.Marshal(&devicev1.OfferCreated{OfferId: offer})
	return &devicev1.DeviceEnvelope{MsgId: "m" + offer, Seq: seq, Type: "OfferCreated", RequiresAck: true, Payload: b,
		ServerTimeMs: time.Now().UnixMilli()}
}

// recv reads n frames from a stream.
func recv(t *testing.T, s *connect.ServerStreamForClient[devicev1.DeviceEnvelope], n int) []uint64 {
	t.Helper()
	var seqs []uint64
	for range n {
		if !s.Receive() {
			t.Fatalf("stream ended: %v", s.Err())
		}
		seqs = append(seqs, s.Msg().GetSeq())
	}
	return seqs
}

func waitStream(t *testing.T, h *hub.Hub, n int) {
	t.Helper()
	for range 200 {
		if h.Len() == n {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("hub has %d streams, want %d", h.Len(), n)
}

func TestSubscribeReplayLiveAckReplace(t *testing.T) {
	f := setup(t, views{})
	ctx := context.Background()
	f.edge.inbox["driver-1"] = []*devicev1.DeviceEnvelope{offerEnv(1, "o1"), offerEnv(2, "o2")}
	f.edge.last["driver-1"] = []*devicev1.DeviceEnvelope{{MsgId: "p", Seq: 3, Type: "DriverPosition"}}

	s1, err := f.client.Subscribe(ctx, req("drv", &devicev1.SubscribeRequest{LastSeq: 1}))
	if err != nil {
		t.Fatal(err)
	}
	if got := recv(t, s1, 2); !slices.Equal(got, []uint64{2, 3}) {
		t.Fatalf("replay %v", got)
	}
	waitStream(t, f.hub, 1)
	epoch := f.edge.conn["driver-1"].Epoch
	if f.edge.conn["driver-1"].Pod != "gw-test" || f.edge.conn["driver-1"].Proto != "h2" {
		t.Fatalf("%+v", f.edge.conn["driver-1"])
	}
	// A frame push-router sent during the replay arrives again: written once.
	f.hub.Deliver("driver-1", epoch, offerEnv(2, "o2"))
	f.hub.Deliver("driver-1", epoch, offerEnv(4, "o4"))
	if got := recv(t, s1, 1); !slices.Equal(got, []uint64{4}) {
		t.Fatalf("live %v", got)
	}

	// Acking an offer tells dispatch when it reached the driver.
	f.edge.inbox["driver-1"] = append(f.edge.inbox["driver-1"], offerEnv(4, "o4"))
	if _, err := f.client.Ack(ctx, req("drv", &devicev1.AckRequest{MsgIds: []string{"mo4", "unknown"}})); err != nil {
		t.Fatal(err)
	}
	if len(f.acks.got) != 1 || f.acks.got[0].GetOfferId() != "o4" || f.acks.got[0].GetDeliveredAtMs() == 0 {
		t.Fatalf("%v", f.acks.got)
	}
	if _, err := f.client.Ack(ctx, req("drv", &devicev1.AckRequest{})); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("empty ack: %v", err)
	}

	// A second stream of the same user replaces the first.
	s2, err := f.client.Subscribe(ctx, req("drv", &devicev1.SubscribeRequest{LastSeq: 4}))
	if err != nil {
		t.Fatal(err)
	}
	if s1.Receive() || connect.CodeOf(s1.Err()) != connect.CodeAborted {
		t.Fatalf("old stream: %v", s1.Err())
	}
	_ = s1.Close()

	// Draining closes it with a reconnect hint.
	waitStream(t, f.hub, 1)
	f.hub.Drain(time.Second)
	if s2.Receive() {
		t.Fatal("frame after drain")
	}
	var ce *connect.Error
	if !errors.As(s2.Err(), &ce) || ce.Code() != connect.CodeUnavailable || ce.Meta().Get("reconnect-after-ms") == "" {
		t.Fatalf("drain: %v", s2.Err())
	}
	_ = s2.Close()
	waitStream(t, f.hub, 0)
	if _, ok := f.edge.conn["driver-1"]; ok {
		t.Fatal("registration left behind")
	}
}

func TestSubscribeRevoked(t *testing.T) {
	f := setup(t, views{})
	s, err := f.client.Subscribe(context.Background(), req("rider", &devicev1.SubscribeRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	waitStream(t, f.hub, 1)
	f.hub.Revoke("rider-1", "s2")
	if s.Receive() || connect.CodeOf(s.Err()) != connect.CodeUnauthenticated {
		t.Fatalf("%v", s.Err())
	}
}

func TestSync(t *testing.T) {
	f := setup(t, views{offer: &devicev1.ActiveOffer{Offer: &devicev1.OfferCreated{OfferId: "o1"}}, online: true})
	res, err := f.client.Sync(context.Background(), req("drv", &devicev1.SyncRequest{}))
	if err != nil || res.Msg.GetDriverState().GetState() != "OFFERED" || res.Msg.GetDriverState().GetStale() {
		t.Fatal(res, err)
	}
	f = setup(t, views{tripErr: errors.New("trip down"), online: true})
	res, err = f.client.Sync(context.Background(), req("drv", &devicev1.SyncRequest{}))
	if err != nil || !res.Msg.GetActiveTrip().GetStale() || !res.Msg.GetDriverState().GetStale() ||
		res.Msg.GetDriverState().GetState() != "AVAILABLE" {
		t.Fatal(res, err)
	}
	f = setup(t, views{trip: &devicev1.TripView{TripId: "t1", State: "ON_TRIP"}})
	res, _ = f.client.Sync(context.Background(), req("rider", &devicev1.SyncRequest{}))
	if res.Msg.GetDriverState() != nil || res.Msg.GetActiveTrip().GetTripId() != "t1" {
		t.Fatal(res.Msg)
	}
}

// Each device has its own limits (gateway TSD §8); what the sweep drops is only old state.
func TestLimitsArePerDevice(t *testing.T) {
	f := setup(t, views{})
	clk := clock.NewFake(time.Now())
	f.srv.cfg.Clock, f.srv.cfg.Limits = clk, DefaultLimits()
	ctx := context.Background()
	send := func(tok string) error {
		_, err := f.client.Ack(ctx, req(tok, &devicev1.AckRequest{MsgIds: []string{"m"}}))
		return err
	}
	for i := range 50 {
		if err := send("drv"); err != nil {
			t.Fatalf("ack %d within the burst: %v", i, err)
		}
	}
	if err := send("drv"); connect.CodeOf(err) != connect.CodeResourceExhausted {
		t.Fatalf("over the burst: %v", err)
	}
	if err := send("rider"); err != nil {
		t.Fatalf("another device pays for it: %v", err)
	}
	clk.Advance(time.Second)
	if err := send("drv"); err != nil {
		t.Fatalf("a second later: %v", err)
	}

	payload, _ := proto.Marshal(&tripv1.TripUpdated{TripId: "t", State: "ON_TRIP"})
	f.srv.Observe("driver-1", &devicev1.DeviceEnvelope{Type: "TripUpdated", Payload: payload})
	clk.Advance(time.Hour)
	f.srv.Sweep()
	if f.srv.interval("driver-1") != IntervalTrip {
		t.Fatal("a ride of an hour lost its ping interval")
	}
	clk.Advance(phaseKept)
	f.srv.Sweep()
	if len(f.srv.phase) != 0 || len(f.srv.devices) != 0 {
		t.Fatalf("kept %d phases and %d devices", len(f.srv.phase), len(f.srv.devices))
	}
}

// Every answer carries the trace it belongs to, a refusal too (ADR-0014 D2).
func TestAnswersCarryTheTrace(t *testing.T) {
	otel.SetTracerProvider(sdktrace.NewTracerProvider())
	otel.SetTextMapPropagator(propagation.TraceContext{})
	f := setup(t, views{})
	const trace = "4bf92f3577b34da6a3ce929d0e0e4736"
	call := func(tok string) string {
		r := req(tok, &devicev1.AckRequest{MsgIds: []string{"m"}})
		r.Header().Set("traceparent", "00-"+trace+"-00f067aa0ba902b7-01")
		res, err := f.client.Ack(context.Background(), r)
		if ce, ok := errors.AsType[*connect.Error](err); ok {
			return ce.Meta().Get("traceresponse")
		}
		return res.Header().Get("traceresponse")
	}
	for _, tok := range []string{"drv", "nobody"} {
		if got := call(tok); !strings.Contains(got, trace) {
			t.Errorf("%s: traceresponse %q", tok, got)
		}
	}
}
