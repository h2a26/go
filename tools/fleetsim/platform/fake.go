package platform

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
	dispatchv1 "github.com/h2a26/go/gen/rh/dispatch/v1"
	"github.com/h2a26/go/gen/rh/dispatch/v1/dispatchv1connect"
	driversupplyv1 "github.com/h2a26/go/gen/rh/driversupply/v1"
	"github.com/h2a26/go/gen/rh/driversupply/v1/driversupplyv1connect"
	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	"github.com/h2a26/go/gen/rh/pricing/v1/pricingv1connect"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/gen/rh/trip/v1/tripv1connect"
	"github.com/h2a26/go/internal/geo"
	"github.com/h2a26/go/tools/fleetsim/engine"
)

// Faults break the fake on purpose, to prove the simulator's invariant checks fire.
type Faults struct {
	ParallelOffers int  // offers per trip at once (the real dispatcher sends one)
	NoAcceptCheck  bool // AcceptOffer skips the trip-state and driver-busy checks (no L2)
}

// Fake is a stand-in for the pricing, trip and dispatch prototypes: enough behaviour to
// exercise external mode end to end without them. Drivers are offered work only after
// GoOnline, as in driver-supply; positions come from the simulator's pings (it is an
// engine.Sink). It offers each searching trip to the nearest free driver, one at a time, and enforces one active assignment per driver and one
// driver per trip, like the trip service's constraints. It is not the dispatch design.
type Fake struct {
	// The simulator drives only the booking calls a driver or rider app makes; the
	// service-to-service RPCs (AssignDriver, GetTrip, …) answer Unimplemented.
	tripv1connect.UnimplementedTripServiceHandler
	driversupplyv1connect.UnimplementedDriverSupplyServiceHandler
	pricingv1connect.UnimplementedPricingServiceHandler
	dispatchv1connect.UnimplementedDispatchServiceHandler

	OfferTTL   time.Duration // hard cap (DSP-BR-03), default 15 s
	MaxRadiusM float64       // default 6 km (DSP-P-03)
	Faults     Faults
	Out        func(*devicev1.OutboundMessage) // device.outbound.v1

	mu      sync.Mutex
	drivers map[string]*fDriver
	quotes  map[string]*fQuote
	trips   map[string]*fTrip
	byReq   map[string]string
	offers  map[string]*fOffer
	busy    map[string]string // driver → trip
	showing map[string]string // driver → live offer
	online  map[string]bool   // GoOnline called; false = offline pending the current trip
	n       atomic.Int64

	Offers, Accepted, AcceptRefused, Completed, Cancelled, ArriveRefused atomic.Int64
}

type fDriver struct {
	pos geo.Point
	at  time.Time
}

type fQuote struct {
	pickup, drop geo.Point
	fare         int64
}

type fTrip struct {
	id, rider, driver, state string
	pickup                   geo.Point
	fare                     int64
	tried                    map[string]bool
	live                     map[string]bool
	ver                      uint64
}

type fOffer struct {
	id, trip, driver string
	hardCap          time.Time
	done             bool
}

var (
	_ pricingv1connect.PricingServiceHandler           = (*Fake)(nil)
	_ tripv1connect.TripServiceHandler                 = (*Fake)(nil)
	_ dispatchv1connect.DispatchServiceHandler         = (*Fake)(nil)
	_ driversupplyv1connect.DriverSupplyServiceHandler = (*Fake)(nil)
	_ engine.Sink                                      = (*Fake)(nil)
)

func (f *Fake) init() {
	if f.drivers != nil {
		return
	}
	if f.OfferTTL == 0 {
		f.OfferTTL = 15 * time.Second
	}
	if f.MaxRadiusM == 0 {
		f.MaxRadiusM = 6000
	}
	f.drivers, f.quotes, f.trips, f.byReq = map[string]*fDriver{}, map[string]*fQuote{}, map[string]*fTrip{}, map[string]string{}
	f.offers, f.busy, f.showing, f.online = map[string]*fOffer{}, map[string]string{}, map[string]string{}, map[string]bool{}
}

func (f *Fake) id(prefix string) string { return fmt.Sprintf("%s-%d", prefix, f.n.Add(1)) }

// Ping implements engine.Sink: the fake's view of where drivers are.
func (f *Fake) Ping(p engine.Ping) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	if p.State == engine.Offline {
		delete(f.drivers, p.DriverID)
		return nil
	}
	f.drivers[p.DriverID] = &fDriver{pos: p.Pos, at: time.Now()}
	return nil
}

// Close implements engine.Sink.
func (f *Fake) Close() error { return nil }

// Handler serves the four services (gRPC, gRPC-Web and Connect).
func (f *Fake) Handler() http.Handler {
	f.mu.Lock()
	f.init()
	f.mu.Unlock()
	mux := http.NewServeMux()
	mux.Handle(pricingv1connect.NewPricingServiceHandler(f))
	mux.Handle(tripv1connect.NewTripServiceHandler(f))
	mux.Handle(dispatchv1connect.NewDispatchServiceHandler(f))
	mux.Handle(driversupplyv1connect.NewDriverSupplyServiceHandler(f))
	return mux
}

// Serve listens on addr with HTTP/1.1 and h2c, and returns the base URL.
func (f *Fake) Serve(ctx context.Context, addr string) (string, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return "", err
	}
	p := new(http.Protocols)
	p.SetHTTP1(true)
	p.SetUnencryptedHTTP2(true)
	srv := &http.Server{Handler: f.Handler(), Protocols: p, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	go func() {
		<-ctx.Done()
		srv.Close()
	}()
	return "http://" + ln.Addr().String(), nil
}

// Run is the fake dispatcher loop: expire offers, offer searching trips.
func (f *Fake) Run(ctx context.Context) {
	t := time.NewTicker(100 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			f.step(now)
		}
	}
}

func (f *Fake) out(user, typ string, msg proto.Message, ttl time.Duration) {
	if f.Out == nil {
		return
	}
	b, _ := proto.Marshal(msg)
	now := time.Now()
	f.Out(&devicev1.OutboundMessage{UserId: user, MustSee: true, Envelope: &devicev1.DeviceEnvelope{
		MsgId: f.id("m"), Type: typ, ServerTimeMs: now.UnixMilli(), ExpiresAtMs: now.Add(ttl).UnixMilli(), RequiresAck: true, Payload: b,
	}})
}

func (f *Fake) tripUpdated(t *fTrip) {
	t.ver++
	f.out(t.rider, "TripUpdated", &tripv1.TripUpdated{TripId: t.id, State: t.state, DriverId: t.driver, Version: t.ver}, 10*time.Minute)
}

func (f *Fake) endOffer(o *fOffer, withdraw bool, reason string) {
	o.done = true
	if f.showing[o.driver] == o.id {
		delete(f.showing, o.driver)
	}
	if t := f.trips[o.trip]; t != nil {
		delete(t.live, o.id)
	}
	if withdraw {
		f.out(o.driver, "OfferWithdrawn", &devicev1.OfferWithdrawn{OfferId: o.id, Reason: reason}, time.Minute)
	}
}

func (f *Fake) step(now time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	for id, o := range f.offers {
		if !o.done && now.After(o.hardCap) {
			f.endOffer(o, true, "EXPIRED")
		}
		if o.done && now.Sub(o.hardCap) > time.Minute {
			delete(f.offers, id)
		}
	}
	per := max(1, f.Faults.ParallelOffers)
	for _, t := range f.trips {
		if t.state != "SEARCHING" {
			continue
		}
		for len(t.live) < per {
			d, eta, ok := f.nearest(t, now)
			if !ok {
				break
			}
			o := &fOffer{id: f.id("off"), trip: t.id, driver: d, hardCap: now.Add(f.OfferTTL)}
			f.offers[o.id], f.showing[d], t.tried[d], t.live[o.id] = o, o.id, true, true
			f.Offers.Add(1)
			f.out(d, "OfferCreated", &devicev1.OfferCreated{OfferId: o.id, TripId: t.id, PickupLatE7: geo.E7(t.pickup.Lat),
				PickupLngE7: geo.E7(t.pickup.Lng), PickupEtaS: uint32(eta), EstEarningsSen: t.fare * 8 / 10, HardCapAtMs: o.hardCap.UnixMilli()}, f.OfferTTL)
		}
	}
}

// nearest finds the closest free driver with a fresh position (a linear scan: the
// fake is for small runs).
func (f *Fake) nearest(t *fTrip, now time.Time) (string, float64, bool) {
	best, bestD := "", math.Inf(1)
	for id, d := range f.drivers {
		if t.tried[id] || !f.online[id] || f.showing[id] != "" || now.Sub(d.at) > 15*time.Second {
			continue
		}
		if _, busy := f.busy[id]; busy {
			continue
		}
		if dist := geo.Distance(d.pos, t.pickup); dist < bestD && dist <= f.MaxRadiusM {
			best, bestD = id, dist
		}
	}
	return best, bestD * 1.3 / (25 / 3.6), best != ""
}

// CreateQuotes implements pricing.
func (f *Fake) CreateQuotes(_ context.Context, r *connect.Request[pricingv1.CreateQuotesRequest]) (*connect.Response[pricingv1.CreateQuotesResponse], error) {
	m := r.Msg
	p, d := geo.FromE7(m.GetPickup().GetLatE7(), m.GetPickup().GetLngE7()), geo.FromE7(m.GetDropoff().GetLatE7(), m.GetDropoff().GetLngE7())
	km := geo.Distance(p, d) * 1.3 / 1000
	fare := int64(400 + 120*km)
	f.mu.Lock()
	f.init()
	id := f.id("q")
	f.quotes[id] = &fQuote{pickup: p, drop: d, fare: fare}
	f.mu.Unlock()
	return connect.NewResponse(&pricingv1.CreateQuotesResponse{Offers: []*pricingv1.QuoteOffer{{Quote: &pricingv1.Quote{
		QuoteId: id, Tier: "standard", TotalMinor: fare, TotalHighMinor: fare, TotalLowMinor: fare,
		ExpiresAtMs: time.Now().Add(5 * time.Minute).UnixMilli(),
	}}}}), nil
}

// CreateTrip implements trip.
func (f *Fake) CreateTrip(_ context.Context, r *connect.Request[tripv1.CreateTripRequest]) (*connect.Response[tripv1.CreateTripResponse], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	if id, ok := f.byReq[r.Msg.GetRequestId()]; ok {
		return connect.NewResponse(&tripv1.CreateTripResponse{TripId: id, State: f.trips[id].state}), nil
	}
	q, ok := f.quotes[r.Msg.GetQuoteId()]
	if !ok {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("QUOTE_NOT_FOUND"))
	}
	delete(f.quotes, r.Msg.GetQuoteId()) // single use
	t := &fTrip{id: f.id("trip"), rider: r.Msg.GetRiderId(), state: "SEARCHING", pickup: q.pickup, fare: q.fare,
		tried: map[string]bool{}, live: map[string]bool{}}
	f.trips[t.id], f.byReq[r.Msg.GetRequestId()] = t, t.id
	return connect.NewResponse(&tripv1.CreateTripResponse{TripId: t.id, State: t.state}), nil
}

// GoOnline implements driver-supply (every simulated driver is eligible).
func (f *Fake) GoOnline(_ context.Context, r *connect.Request[driversupplyv1.GoOnlineRequest]) (*connect.Response[driversupplyv1.GoOnlineResponse], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	f.online[r.Msg.GetDriverId()] = true
	return connect.NewResponse(&driversupplyv1.GoOnlineResponse{Status: "ONLINE"}), nil
}

// GoOffline implements driver-supply: pending while the driver is on a trip.
func (f *Fake) GoOffline(_ context.Context, r *connect.Request[driversupplyv1.GoOfflineRequest]) (*connect.Response[driversupplyv1.GoOfflineResponse], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	id := r.Msg.GetDriverId()
	if _, busy := f.busy[id]; busy {
		f.online[id] = false
		return connect.NewResponse(&driversupplyv1.GoOfflineResponse{Status: "PENDING"}), nil
	}
	delete(f.online, id)
	return connect.NewResponse(&driversupplyv1.GoOfflineResponse{Status: "OFFLINE"}), nil
}

// AcceptOffer implements dispatch.
func (f *Fake) AcceptOffer(_ context.Context, r *connect.Request[dispatchv1.AcceptOfferRequest]) (*connect.Response[dispatchv1.AcceptOfferResponse], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	o, ok := f.offers[r.Msg.GetOfferId()]
	if !ok || o.driver != r.Msg.GetDriverId() {
		f.AcceptRefused.Add(1)
		return nil, connect.NewError(connect.CodeNotFound, errors.New("OFFER_NOT_FOUND"))
	}
	if o.done || time.Now().After(o.hardCap) {
		f.AcceptRefused.Add(1)
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("OFFER_EXPIRED"))
	}
	t := f.trips[o.trip]
	if !f.Faults.NoAcceptCheck {
		_, busy := f.busy[o.driver]
		if t.state != "SEARCHING" || busy {
			f.AcceptRefused.Add(1)
			f.endOffer(o, false, "")
			return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("TRIP_NOT_AVAILABLE"))
		}
	}
	f.endOffer(o, false, "")
	t.state, t.driver = "DRIVER_ASSIGNED", o.driver
	f.busy[o.driver] = t.id
	if !f.Faults.NoAcceptCheck {
		for id := range t.live { // parallel offers lose the race
			f.endOffer(f.offers[id], true, "TAKEN")
		}
	}
	f.Accepted.Add(1)
	f.tripUpdated(t)
	return connect.NewResponse(&dispatchv1.AcceptOfferResponse{TripId: t.id}), nil
}

// DeclineOffer implements dispatch.
func (f *Fake) DeclineOffer(_ context.Context, r *connect.Request[dispatchv1.DeclineOfferRequest]) (*connect.Response[dispatchv1.DeclineOfferResponse], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	if o, ok := f.offers[r.Msg.GetOfferId()]; ok && !o.done && o.driver == r.Msg.GetDriverId() {
		f.endOffer(o, false, "")
	}
	return connect.NewResponse(&dispatchv1.DeclineOfferResponse{}), nil
}

func (f *Fake) driverTrip(tripID, driverID, want string) (*fTrip, error) {
	t, ok := f.trips[tripID]
	if !ok || t.driver != driverID {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("TRIP_NOT_FOUND"))
	}
	if t.state != want {
		return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("trip is %s, want %s", t.state, want))
	}
	return t, nil
}

// MarkArrived implements trip, with the pickup geofence check (500 m here).
func (f *Fake) MarkArrived(_ context.Context, r *connect.Request[tripv1.MarkArrivedRequest]) (*connect.Response[tripv1.MarkArrivedResponse], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	t, err := f.driverTrip(r.Msg.GetTripId(), r.Msg.GetDriverId(), "DRIVER_ASSIGNED")
	if err != nil {
		f.ArriveRefused.Add(1)
		return nil, err
	}
	if d := f.drivers[t.driver]; d == nil || geo.Distance(d.pos, t.pickup) > 500 {
		f.ArriveRefused.Add(1)
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("NOT_AT_PICKUP"))
	}
	t.state = "DRIVER_ARRIVED"
	f.tripUpdated(t)
	return connect.NewResponse(&tripv1.MarkArrivedResponse{}), nil
}

// StartTrip implements trip.
func (f *Fake) StartTrip(_ context.Context, r *connect.Request[tripv1.StartTripRequest]) (*connect.Response[tripv1.StartTripResponse], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	t, err := f.driverTrip(r.Msg.GetTripId(), r.Msg.GetDriverId(), "DRIVER_ARRIVED")
	if err != nil {
		return nil, err
	}
	t.state = "ON_TRIP"
	f.tripUpdated(t)
	return connect.NewResponse(&tripv1.StartTripResponse{}), nil
}

// CompleteTrip implements trip.
func (f *Fake) CompleteTrip(_ context.Context, r *connect.Request[tripv1.CompleteTripRequest]) (*connect.Response[tripv1.CompleteTripResponse], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	t, err := f.driverTrip(r.Msg.GetTripId(), r.Msg.GetDriverId(), "ON_TRIP")
	if err != nil {
		return nil, err
	}
	t.state = "COMPLETED"
	delete(f.busy, t.driver)
	if on, ok := f.online[t.driver]; ok && !on { // offline was pending this trip
		delete(f.online, t.driver)
	}
	f.Completed.Add(1)
	f.tripUpdated(t)
	return connect.NewResponse(&tripv1.CompleteTripResponse{FareSen: t.fare}), nil
}

// CancelTrip implements trip. A driver cancel sends the trip back to searching without
// that driver; any other actor ends it.
func (f *Fake) CancelTrip(_ context.Context, r *connect.Request[tripv1.CancelTripRequest]) (*connect.Response[tripv1.CancelTripResponse], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	t, ok := f.trips[r.Msg.GetTripId()]
	if !ok {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("TRIP_NOT_FOUND"))
	}
	switch t.state {
	case "COMPLETED", "CANCELLED":
		return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("trip is %s", t.state))
	}
	for id := range t.live {
		f.endOffer(f.offers[id], true, "TRIP_CANCELLED")
	}
	if t.driver != "" {
		delete(f.busy, t.driver)
	}
	if r.Msg.GetActor() == "DRIVER" {
		t.tried[t.driver] = true
		t.state, t.driver = "SEARCHING", ""
	} else {
		t.state = "CANCELLED"
		f.Cancelled.Add(1)
	}
	f.tripUpdated(t)
	return connect.NewResponse(&tripv1.CancelTripResponse{}), nil
}
