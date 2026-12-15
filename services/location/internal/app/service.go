package app

import (
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/h2a26/go/internal/clock"
	"github.com/h2a26/go/internal/svctypes"
	"github.com/h2a26/go/services/location/internal/domain"
)

// Deps are the service's collaborators. TripSvc, Supply and Outbound are needed only by
// the ingest components; the query API uses the Valkey ports alone.
type Deps struct {
	Index     Index
	Trips     Trips
	Traces    Traces
	Queue     ReconcileQueue
	Viewports Viewports
	Samples   SupplySamples
	TripSvc   TripService
	Supply    SupplyService
	Outbound  Outbound
	Clock     clock.Clock
	Params    domain.Params
	// Types is the service type registry, read from pricing (ADR-0020 r2); nil means the
	// launch registry.
	Types *svctypes.Reader
}

// types is the service type registry in force.
func (s *Service) types() svctypes.Registry { return s.Types.Get() }

// Service implements the use cases.
type Service struct {
	Deps
	pings    atomic.Uint64
	tripMemo memo
	throttle throttle
	m        metrics
}

type metrics struct {
	freshness  metric.Float64Histogram
	stale      metric.Int64Counter
	suspect    metric.Int64Counter
	reconciled metric.Int64Counter
	conflicts  metric.Int64Counter
	candidates metric.Int64Histogram
	unknown    metric.Int64Gauge
	positions  metric.Int64Counter
}

// New returns a Service.
func New(d Deps) *Service {
	mt := otel.Meter("github.com/h2a26/go/services/location")
	s := &Service{Deps: d}
	s.m.freshness, _ = mt.Float64Histogram("rh_location_freshness_seconds", metric.WithUnit("s"),
		metric.WithDescription("Gateway receive to indexed"),
		metric.WithExplicitBucketBoundaries(0.05, 0.1, 0.25, 0.5, 1, 2, 3, 5, 10, 30))
	s.m.stale, _ = mt.Int64Counter("rh_location_stale_pings_total", metric.WithDescription("Pings not newer than the indexed seq"))
	s.m.suspect, _ = mt.Int64Counter("rh_location_suspect_pings_total", metric.WithDescription("Mock or impossible-speed pings, by reason"))
	s.m.reconciled, _ = mt.Int64Counter("rh_location_reconciled_total", metric.WithDescription("Reconciler outcomes"))
	s.m.conflicts, _ = mt.Int64Counter("rh_location_state_conflicts_total", metric.WithDescription("Applier CAS misses, queued for reconciliation"))
	s.m.candidates, _ = mt.Int64Histogram("rh_location_nearby_candidates", metric.WithDescription("Drivers returned by Nearby"),
		metric.WithExplicitBucketBoundaries(0, 1, 2, 5, 10, 20, 50, 100))
	s.m.unknown, _ = mt.Int64Gauge("rh_location_unknown_state_drivers", metric.WithDescription("Drivers with a live position in state unknown"))
	s.m.positions, _ = mt.Int64Counter("rh_location_rider_positions_total", metric.WithDescription("DriverPosition messages sent to riders"))
	return s
}

func kv(k, v string) metric.MeasurementOption { return metric.WithAttributes(attribute.String(k, v)) }

// memo is the trace recorder's short-lived copy of drvtrip (TSD §5.3). Each driver's
// pings arrive on one partition, so one consumer sees all of them and the copy is only
// as stale as its TTL.
type memo struct {
	mu sync.Mutex
	m  map[string]memoEntry
}

type memoEntry struct {
	t  domain.DriverTrip
	at time.Time
}

func (c *memo) get(id string, now time.Time, ttl time.Duration) (domain.DriverTrip, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[id]
	if !ok || now.Sub(e.at) > ttl {
		return domain.DriverTrip{}, false
	}
	return e.t, true
}

func (c *memo) put(id string, t domain.DriverTrip, now time.Time, ttl time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]memoEntry{}
	}
	if len(c.m) > 100_000 {
		for k, e := range c.m {
			if now.Sub(e.at) > ttl {
				delete(c.m, k)
			}
		}
	}
	c.m[id] = memoEntry{t, now}
}

// throttle lets one event per key through every interval (DriverPosition per trip).
type throttle struct {
	mu   sync.Mutex
	last map[string]time.Time
}

func (t *throttle) allow(key string, now time.Time, every time.Duration) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.last == nil {
		t.last = map[string]time.Time{}
	}
	if now.Sub(t.last[key]) < every {
		return false
	}
	if len(t.last) > 50_000 {
		for k, at := range t.last {
			if now.Sub(at) > time.Minute {
				delete(t.last, k)
			}
		}
	}
	t.last[key] = now
	return true
}

func (s *Service) now() time.Time { return s.Clock.Now() }
