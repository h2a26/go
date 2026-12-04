package platform

import (
	"context"
	"math/rand/v2"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	commonv1 "github.com/h2a26/go/gen/rh/common/v1"
	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
	driversupplyv1 "github.com/h2a26/go/gen/rh/driversupply/v1"
	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/tools/devicesim/fakegw"
	"github.com/h2a26/go/tools/fleetsim/demand"
	"github.com/h2a26/go/tools/fleetsim/engine"
	"github.com/h2a26/go/tools/fleetsim/roadgraph"
	"github.com/h2a26/go/tools/internal/geo"
	"github.com/h2a26/go/tools/internal/poi"
	"github.com/h2a26/go/tools/internal/testjwt"
)

var kl = geo.Point{Lat: 3.1390, Lng: 101.6869}

const speed = 20.0 // simulated seconds per wall second

// runAgainstFake runs a small burst scenario against the fake platform over gRPC.
func runAgainstFake(t *testing.T, faults Faults) (*engine.Engine, *Fake, *Platform) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fake := &Fake{OfferTTL: time.Duration(float64(15*time.Second) / speed), Faults: faults}
	src := NewChanSource()
	fake.Out = src.Publish
	url, err := fake.Serve(ctx, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go fake.Run(ctx)
	p := New(Config{PricingURL: url, TripURL: url, DispatchURL: url, DriverSupplyURL: url}, src)
	if err := p.Connect(ctx); err != nil {
		t.Fatal(err)
	}

	g := roadgraph.Grid(kl, 41, 250)
	pois := []poi.POI{{Name: "a", P: geo.Offset(kl, 45, 2000), Weight: 1}, {Name: "b", P: geo.Offset(kl, 225, 2500), Weight: 1}}
	dm := demand.FromPOIs(pois, kl, 4500, rand.New(rand.NewPCG(7, 1)))
	sc := &engine.Scenario{Name: "ext", Stage: "launch", StartHour: 14, Minutes: 4, DemandScale: 0.01, SupplyScale: 0.02,
		Events: []engine.Event{{Kind: "burst", FromMin: 0.5, ToMin: 2.5, Centre: kl, RadiusM: 1500, Count: 40}}}
	e, err := engine.New(g, sc, engine.DefaultParams(), dm, time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC), 7)
	if err != nil {
		t.Fatal(err)
	}
	e.Speed = speed
	e.Sink = fake
	e.UsePlatform(p)
	if err := e.Run(ctx, true); err != nil {
		t.Fatal(err)
	}
	return e, fake, p
}

func TestExternalModeAgainstFake(t *testing.T) {
	e, fake, p := runAgainstFake(t, Faults{})
	c := e.M.Result.Counters
	t.Logf("sim %v", c)
	t.Logf("fake offers %d accepted %d refused %d completed %d", fake.Offers.Load(), fake.Accepted.Load(), fake.AcceptRefused.Load(), fake.Completed.Load())
	rep := p.Report()
	for name, cs := range rep.Calls {
		t.Logf("%s %v p50 %.1f ms", name, cs.Codes, cs.Latency.P50Ms)
	}
	if c["double_assignments"] != 0 || c["ext_offer_to_busy"] != 0 {
		t.Fatalf("invariant broken: %v", c)
	}
	if c["ext_book_failed"] != 0 || rep.Calls["trip.CreateTrip"].Codes["ok"] < 30 {
		t.Fatalf("bookings failed: %v", rep.Calls["trip.CreateTrip"].Codes)
	}
	if c["offers_accepted"] < 15 {
		t.Fatalf("only %d assignments", c["offers_accepted"])
	}
	if rep.Calls["driversupply.GoOnline"].Codes["ok"] == 0 {
		t.Fatalf("no driver went online: %v", rep.Calls)
	}
	if rep.Calls["trip.MarkArrived"].Codes["ok"] == 0 {
		t.Fatalf("no pickups reported: %v", rep.Calls)
	}
	if e.M.Result.Latency["time_to_first_offer"].Count == 0 {
		t.Fatal("time to first offer not recorded")
	}
}

func TestDoubleAssignmentIsDetected(t *testing.T) {
	// A platform that sends parallel offers and skips its accept check must be caught.
	e, _, _ := runAgainstFake(t, Faults{ParallelOffers: 3, NoAcceptCheck: true})
	if n := e.M.Result.Counters["double_assignments"]; n == 0 {
		t.Fatal("the simulator missed double assignments")
	} else {
		t.Logf("double assignments detected: %d", n)
	}
}

func TestFromEnvelope(t *testing.T) {
	offer, _ := proto.Marshal(&devicev1.OfferCreated{OfferId: "o1", TripId: "t1", PickupLatE7: geo.E7(kl.Lat), PickupLngE7: geo.E7(kl.Lng),
		PickupEtaS: 120, HardCapAtMs: 1_800_000_000_000})
	ev, ok := FromEnvelope("drv-0000005", &devicev1.DeviceEnvelope{Type: "OfferCreated", Payload: offer})
	if !ok || ev.Kind != engine.EvOfferCreated || ev.OfferID != "o1" || ev.TripID != "t1" || ev.EtaS != 120 || ev.HardCap.UnixMilli() != 1_800_000_000_000 {
		t.Fatalf("%+v", ev)
	}
	if geo.Distance(ev.Pickup, kl) > 1 {
		t.Fatal("pickup")
	}
	if _, ok := FromEnvelope("rdr-0000005", &devicev1.DeviceEnvelope{Type: "OfferCreated", Payload: offer}); ok {
		t.Fatal("offer on a rider copy accepted")
	}
	upd, _ := proto.Marshal(&tripv1.TripUpdated{TripId: "t1", State: "NO_DRIVER"})
	if _, ok := FromEnvelope("drv-0000005", &devicev1.DeviceEnvelope{Type: "TripUpdated", Payload: upd}); ok {
		t.Fatal("trip update counted on the driver copy")
	}
	if ev, ok := FromEnvelope("rdr-0000005", &devicev1.DeviceEnvelope{Type: "TripUpdated", Payload: upd}); !ok || ev.State != "NO_DRIVER" {
		t.Fatalf("%+v", ev)
	}
	if _, ok := FromEnvelope("drv-1", &devicev1.DeviceEnvelope{Type: "DriverPosition"}); ok {
		t.Fatal("unknown type accepted")
	}
}

func TestDeviceSource(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	key, err := testjwt.Generate("fleetsim-test")
	if err != nil {
		t.Fatal(err)
	}
	ver, err := testjwt.NewVerifier(testjwt.JWKS{Keys: []testjwt.JWK{key.Public()}})
	if err != nil {
		t.Fatal(err)
	}
	srvTLS, pool, err := fakegw.SelfSigned("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	gw := fakegw.New(fakegw.Config{Verifier: ver})
	srv, err := fakegw.Listen("127.0.0.1:0", srvTLS, gw.Handler())
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	src := &DeviceSource{Target: srv.Addr, TLS: tlsTrusting(pool), Key: key}
	events := make(chan engine.PlatformEvent, 8)
	if err := src.Start(ctx, func(ev engine.PlatformEvent) { events <- ev }); err != nil {
		t.Fatal(err)
	}
	const drv = "drv-0000003"
	src.Online(drv)
	// Must-see frames wait in the gateway inbox, so the offer arrives whether the stream
	// opens before or after the push.
	b, _ := proto.Marshal(&devicev1.OfferCreated{OfferId: "o9", TripId: "t9", HardCapAtMs: time.Now().Add(15 * time.Second).UnixMilli()})
	gw.Push(drv, "OfferCreated", b, 15*time.Second, true)
	select {
	case ev := <-events:
		if ev.Kind != engine.EvOfferCreated || ev.OfferID != "o9" || ev.DriverID != drv {
			t.Fatalf("%+v", ev)
		}
	case <-ctx.Done():
		t.Fatal("offer not delivered")
	}
	for i := range 3 {
		_ = src.Ping(engine.Ping{DriverID: drv, Seq: uint64(i + 1), Pos: kl, At: time.Now()})
	}
	for src.Acks.Load() == 0 || src.Points.Load() < 3 {
		select {
		case <-ctx.Done():
			t.Fatalf("acks %d points %d", src.Acks.Load(), src.Points.Load())
		case <-time.After(20 * time.Millisecond):
		}
	}
	if gw.Stats.Acks.Load() == 0 || gw.Stats.Points.Load() < 3 {
		t.Fatalf("gateway saw acks %d points %d", gw.Stats.Acks.Load(), gw.Stats.Points.Load())
	}
	src.Offline(drv)
}

// The platform offers work only to drivers who went online with driver-supply, as the
// real dispatcher does; pings alone are not enough.
func TestFakeNeedsGoOnline(t *testing.T) {
	ctx := context.Background()
	f := &Fake{}
	var offers int
	f.Out = func(m *devicev1.OutboundMessage) {
		if m.GetEnvelope().GetType() == "OfferCreated" {
			offers++
		}
	}
	_ = f.Ping(engine.Ping{DriverID: "drv-0000001", Pos: kl, State: engine.Available})
	q, err := f.CreateQuotes(ctx, connect.NewRequest(&pricingv1.CreateQuotesRequest{Pickup: &commonv1.LatLng{LatE7: geo.E7(kl.Lat), LngE7: geo.E7(kl.Lng)},
		Dropoff: &commonv1.LatLng{LatE7: geo.E7(kl.Lat + 0.02), LngE7: geo.E7(kl.Lng)}}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.CreateTrip(ctx, connect.NewRequest(&tripv1.CreateTripRequest{RequestId: "r1", QuoteId: q.Msg.GetOffers()[0].GetQuote().GetQuoteId()})); err != nil {
		t.Fatal(err)
	}
	f.step(time.Now())
	if offers != 0 {
		t.Fatal("offered a driver who never went online")
	}
	if _, err := f.GoOnline(ctx, connect.NewRequest(&driversupplyv1.GoOnlineRequest{DriverId: "drv-0000001"})); err != nil {
		t.Fatal(err)
	}
	f.step(time.Now())
	if offers != 1 {
		t.Fatalf("%d offers after GoOnline", offers)
	}
}
