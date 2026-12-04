// Package platform connects the fleet simulator to the platform prototypes (S-04
// external mode): Connect gRPC clients for pricing, trip and dispatch, event sources
// for offers and trip updates (device.outbound.v1 on Kafka, or the device protocol
// through a gateway), and an in-process fake platform for tests and dry runs.
package platform

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"

	commonv1 "github.com/h2a26/go/gen/rh/common/v1"
	dispatchv1 "github.com/h2a26/go/gen/rh/dispatch/v1"
	"github.com/h2a26/go/gen/rh/dispatch/v1/dispatchv1connect"
	driversupplyv1 "github.com/h2a26/go/gen/rh/driversupply/v1"
	"github.com/h2a26/go/gen/rh/driversupply/v1/driversupplyv1connect"
	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	"github.com/h2a26/go/gen/rh/pricing/v1/pricingv1connect"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/gen/rh/trip/v1/tripv1connect"
	"github.com/h2a26/go/tools/fleetsim/engine"
	"github.com/h2a26/go/tools/internal/geo"
	"github.com/h2a26/go/tools/internal/stats"
)

// Config says where the services are and how hard to drive them.
type Config struct {
	PricingURL, TripURL, DispatchURL, DriverSupplyURL string
	// TLS for https:// URLs; http:// URLs use HTTP/2 without TLS (h2c), as pods do
	// behind the mesh's ztunnel.
	TLS     *tls.Config
	Workers int           // concurrent calls (default 128)
	Queue   int           // calls waiting for a worker (default 16384)
	Timeout time.Duration // per call (default 5 s)
	Tier    string        // vehicle tier quoted (default "standard")
}

// Source delivers pushed messages (offers, withdrawals, trip updates).
type Source interface {
	Start(ctx context.Context, emit func(engine.PlatformEvent)) error
}

// Platform implements engine.Platform over gRPC.
type Platform struct {
	cfg      Config
	pricing  pricingv1connect.PricingServiceClient
	trip     tripv1connect.TripServiceClient
	dispatch dispatchv1connect.DispatchServiceClient
	supply   driversupplyv1connect.DriverSupplyServiceClient
	src      Source
	jobs     chan func(context.Context)
	events   chan engine.PlatformEvent
	ctx      context.Context
	wg       sync.WaitGroup

	mu      sync.Mutex
	latency map[string]*stats.Histogram
	errs    map[string]map[string]int64
	dropped atomic.Int64
	onlines atomic.Int64
}

var _ engine.Platform = (*Platform)(nil)

// HTTPClient returns a client speaking HTTP/2 only: h2c for http:// and TLS for https://.
func HTTPClient(tlsConf *tls.Config) *http.Client {
	p := new(http.Protocols)
	p.SetHTTP2(true)
	p.SetUnencryptedHTTP2(true)
	return &http.Client{Transport: &http.Transport{
		Protocols: p, TLSClientConfig: tlsConf, MaxIdleConnsPerHost: 16, IdleConnTimeout: 90 * time.Second,
		HTTP2: &http.HTTP2Config{SendPingTimeout: 15 * time.Second},
	}}
}

// New builds the clients. Connect must be called before the engine runs.
func New(cfg Config, src Source) *Platform {
	if cfg.Workers <= 0 {
		cfg.Workers = 128
	}
	if cfg.Queue <= 0 {
		cfg.Queue = 16384
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 5 * time.Second
	}
	if cfg.Tier == "" {
		cfg.Tier = "standard"
	}
	hc := HTTPClient(cfg.TLS)
	opt := connect.WithGRPC()
	return &Platform{
		cfg: cfg, src: src,
		pricing:  pricingv1connect.NewPricingServiceClient(hc, cfg.PricingURL, opt),
		trip:     tripv1connect.NewTripServiceClient(hc, cfg.TripURL, opt),
		dispatch: dispatchv1connect.NewDispatchServiceClient(hc, cfg.DispatchURL, opt),
		supply:   driversupplyv1connect.NewDriverSupplyServiceClient(hc, cfg.DriverSupplyURL, opt),
		jobs:     make(chan func(context.Context), cfg.Queue),
		events:   make(chan engine.PlatformEvent, 1<<16),
		latency:  map[string]*stats.Histogram{},
		errs:     map[string]map[string]int64{},
	}
}

// Connect starts the workers and the event source; they run until ctx ends.
func (p *Platform) Connect(ctx context.Context) error {
	p.ctx = ctx
	for range p.cfg.Workers {
		p.wg.Add(1)
		go func() {
			defer p.wg.Done()
			for {
				select {
				case <-ctx.Done():
					return
				case job := <-p.jobs:
					job(ctx)
				}
			}
		}()
	}
	if p.src == nil {
		return errors.New("platform: no event source")
	}
	return p.src.Start(ctx, p.emit)
}

// Wait returns when the workers have stopped (after ctx ends).
func (p *Platform) Wait() { p.wg.Wait() }

func (p *Platform) emit(ev engine.PlatformEvent) {
	if ev.At.IsZero() {
		ev.At = time.Now()
	}
	select {
	case p.events <- ev:
	case <-p.ctx.Done():
	}
}

// Events implements engine.Platform.
func (p *Platform) Events() <-chan engine.PlatformEvent { return p.events }

// Online implements engine.Presence: the driver's app connects (when the source holds
// one stream per driver) and the driver goes online with driver-supply, which makes them
// available to dispatch (driver-supply TSD §5.3). Without GoOnline the platform never
// offers the driver anything.
func (p *Platform) Online(driverID string) {
	if pr, ok := p.src.(engine.Presence); ok {
		pr.Online(driverID)
	}
	n := p.onlines.Add(1)
	p.submit(func(ctx context.Context) {
		_ = p.call(ctx, "driversupply.GoOnline", func(ctx context.Context) error {
			_, err := p.supply.GoOnline(ctx, connect.NewRequest(&driversupplyv1.GoOnlineRequest{
				RequestId: fmt.Sprintf("on-%s-%d", driverID, n), DriverId: driverID,
				VehicleId: "veh-" + driverID, DeviceId: "sim-" + driverID,
			}))
			return err
		})
	}, nil)
}

// Offline implements engine.Presence: GoOffline, then the app disconnects.
func (p *Platform) Offline(driverID string) {
	p.submit(func(ctx context.Context) {
		_ = p.call(ctx, "driversupply.GoOffline", func(ctx context.Context) error {
			_, err := p.supply.GoOffline(ctx, connect.NewRequest(&driversupplyv1.GoOfflineRequest{DriverId: driverID}))
			return err
		})
	}, nil)
	if pr, ok := p.src.(engine.Presence); ok {
		pr.Offline(driverID)
	}
}

// submit queues a call; when the queue is full the call is dropped and onDrop runs,
// so the simulation never waits on the platform.
func (p *Platform) submit(job func(context.Context), onDrop func()) {
	select {
	case p.jobs <- job:
	default:
		p.dropped.Add(1)
		if onDrop != nil {
			onDrop()
		}
	}
}

// call times one RPC and counts its outcome by code.
func (p *Platform) call(ctx context.Context, method string, fn func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, p.cfg.Timeout)
	defer cancel()
	t0 := time.Now()
	err := fn(ctx)
	d := time.Since(t0)
	code := "ok"
	if err != nil {
		code = connect.CodeOf(err).String()
	}
	p.mu.Lock()
	h := p.latency[method]
	if h == nil {
		h = stats.New()
		p.latency[method] = h
	}
	h.Record(d)
	if p.errs[method] == nil {
		p.errs[method] = map[string]int64{}
	}
	p.errs[method][code]++
	p.mu.Unlock()
	return err
}

func latLng(pt geo.Point) *commonv1.LatLng {
	return &commonv1.LatLng{LatE7: geo.E7(pt.Lat), LngE7: geo.E7(pt.Lng)}
}

// Book implements engine.Platform: CreateQuotes, then CreateTrip with the quote.
func (p *Platform) Book(b engine.Booking) {
	fail := func(err error) { p.emit(engine.PlatformEvent{Kind: engine.EvBookFailed, Req: b.Req, Err: err}) }
	p.submit(func(ctx context.Context) {
		var quote string
		err := p.call(ctx, "pricing.CreateQuotes", func(ctx context.Context) error {
			r, err := p.pricing.CreateQuotes(ctx, connect.NewRequest(&pricingv1.CreateQuotesRequest{
				RiderId: b.RiderID, SessionId: "s-" + b.RiderID, Pickup: latLng(b.Pickup), Dropoff: latLng(b.Drop), Tiers: []string{p.cfg.Tier},
			}))
			if err == nil {
				if len(r.Msg.GetOffers()) == 0 {
					return connect.NewError(connect.CodeNotFound, errors.New("no quote"))
				}
				quote = r.Msg.GetOffers()[0].GetQuote().GetQuoteId()
			}
			return err
		})
		if err != nil {
			fail(err)
			return
		}
		var trip string
		err = p.call(ctx, "trip.CreateTrip", func(ctx context.Context) error {
			r, err := p.trip.CreateTrip(ctx, connect.NewRequest(&tripv1.CreateTripRequest{
				RequestId: b.RequestID, RiderId: b.RiderID, QuoteId: quote, PaymentMethodId: "pm-cash",
			}))
			if err == nil {
				trip = r.Msg.GetTripId()
			}
			return err
		})
		if err != nil {
			fail(err)
			return
		}
		p.emit(engine.PlatformEvent{Kind: engine.EvBooked, Req: b.Req, TripID: trip})
	}, func() { fail(errors.New("call queue full")) })
}

// Accept implements engine.Platform.
func (p *Platform) Accept(offerID, driverID, requestID string) {
	rejected := func(err error) {
		p.emit(engine.PlatformEvent{Kind: engine.EvAcceptRejected, OfferID: offerID, DriverID: driverID, Err: err})
	}
	p.submit(func(ctx context.Context) {
		var trip string
		err := p.call(ctx, "dispatch.AcceptOffer", func(ctx context.Context) error {
			r, err := p.dispatch.AcceptOffer(ctx, connect.NewRequest(&dispatchv1.AcceptOfferRequest{
				OfferId: offerID, DriverId: driverID, RequestId: requestID,
			}))
			if err == nil {
				trip = r.Msg.GetTripId()
			}
			return err
		})
		if err != nil {
			rejected(err)
			return
		}
		p.emit(engine.PlatformEvent{Kind: engine.EvAccepted, OfferID: offerID, DriverID: driverID, TripID: trip})
	}, func() { rejected(errors.New("call queue full")) })
}

// Decline implements engine.Platform.
func (p *Platform) Decline(offerID, driverID, reason string) {
	p.submit(func(ctx context.Context) {
		_ = p.call(ctx, "dispatch.DeclineOffer", func(ctx context.Context) error {
			_, err := p.dispatch.DeclineOffer(ctx, connect.NewRequest(&dispatchv1.DeclineOfferRequest{OfferId: offerID, DriverId: driverID, Reason: reason}))
			return err
		})
	}, nil)
}

// Arrived implements engine.Platform.
func (p *Platform) Arrived(tripID, driverID string) {
	p.submit(func(ctx context.Context) {
		_ = p.call(ctx, "trip.MarkArrived", func(ctx context.Context) error {
			_, err := p.trip.MarkArrived(ctx, connect.NewRequest(&tripv1.MarkArrivedRequest{TripId: tripID, DriverId: driverID}))
			return err
		})
	}, nil)
}

// StartTrip implements engine.Platform.
func (p *Platform) StartTrip(tripID, driverID string) {
	p.submit(func(ctx context.Context) {
		_ = p.call(ctx, "trip.StartTrip", func(ctx context.Context) error {
			_, err := p.trip.StartTrip(ctx, connect.NewRequest(&tripv1.StartTripRequest{TripId: tripID, DriverId: driverID}))
			return err
		})
	}, nil)
}

// Complete implements engine.Platform.
func (p *Platform) Complete(tripID, driverID string, finalSeq uint64, at geo.Point) {
	p.submit(func(ctx context.Context) {
		_ = p.call(ctx, "trip.CompleteTrip", func(ctx context.Context) error {
			_, err := p.trip.CompleteTrip(ctx, connect.NewRequest(&tripv1.CompleteTripRequest{
				TripId: tripID, DriverId: driverID, FinalSeq: finalSeq, FinalPoint: latLng(at),
			}))
			return err
		})
	}, nil)
}

// Cancel implements engine.Platform.
func (p *Platform) Cancel(tripID, actor, reason string) {
	p.submit(func(ctx context.Context) {
		_ = p.call(ctx, "trip.CancelTrip", func(ctx context.Context) error {
			_, err := p.trip.CancelTrip(ctx, connect.NewRequest(&tripv1.CancelTripRequest{TripId: tripID, Actor: actor, Reason: reason}))
			return err
		})
	}, nil)
}

// CallStats is one RPC's latency and outcomes.
type CallStats struct {
	Latency stats.Summary    `json:"latency"`
	Codes   map[string]int64 `json:"codes"`
}

// Report summarises the calls made.
type Report struct {
	Calls   map[string]CallStats `json:"calls"`
	Dropped int64                `json:"dropped_calls"`
}

// Report returns call statistics so far.
func (p *Platform) Report() Report {
	p.mu.Lock()
	defer p.mu.Unlock()
	r := Report{Calls: map[string]CallStats{}, Dropped: p.dropped.Load()}
	names := make([]string, 0, len(p.latency))
	for n := range p.latency {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		codes := map[string]int64{}
		for k, v := range p.errs[n] {
			codes[k] = v
		}
		r.Calls[n] = CallStats{Latency: p.latency[n].Summarize(), Codes: codes}
	}
	return r
}

func logf(format string, args ...any) { log.Printf("platform: "+format, args...) }
