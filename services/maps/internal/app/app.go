// Package app is the maps service (maps TSD): a facade over Valhalla for routes, ETA
// matrices and map matching, plus the zone index. No other service calls Valhalla.
package app

import (
	"context"
	"errors"
	"fmt"
	"github.com/h2a26/go/internal/params"
	"log/slog"
	"math"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/uber/h3-go/v4"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"google.golang.org/protobuf/proto"

	commonv1 "github.com/h2a26/go/gen/rh/common/v1"
	mapsv1 "github.com/h2a26/go/gen/rh/maps/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/clock"
	"github.com/h2a26/go/internal/geo"
	"github.com/h2a26/go/internal/mapmatch"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/internal/valhalla"
	"github.com/h2a26/go/services/maps/internal/zones"
)

// ErrorInfo reasons (maps TSD §2).
const (
	ReasonNoRoute             = "NO_ROUTE"
	ReasonTraceTooSparse      = "TRACE_TOO_SPARSE"
	ReasonNoMatch             = "NO_MATCH"
	ReasonProviderUnavailable = "PROVIDER_UNAVAILABLE"
	ReasonUnknownCity         = "UNKNOWN_CITY"
)

// Valhalla is the routing and matching pools (one locally).
type Valhalla interface {
	RouteWith(ctx context.Context, points []geo.Point, costing string, o valhalla.RouteOptions) (*valhalla.RouteResult, error)
	Matrix(ctx context.Context, sources, targets []geo.Point, costing string) (*valhalla.MatrixResult, error)
	EdgeWalk(ctx context.Context, shape []geo.Point, costing string) ([]valhalla.Edge, error)
	mapmatch.Matcher
}

// RouteCache keeps serialised routes in valkey-edge (`rt:*`, TSD §3).
type RouteCache interface {
	Get(ctx context.Context, key string) ([]byte, bool, error)
	Put(ctx context.Context, key string, v []byte, ttl time.Duration) error
}

// Events sends TraceMatched to maps.trace.matched.v1 (best effort, TSD §5.4 step 5).
type Events interface {
	TraceMatched(ctx context.Context, e *mapsv1.TraceMatched)
}

// Data is what can be reloaded without a restart.
type Data struct {
	Index *zones.Index
	Tolls *mapmatch.Tolls
}

// Service answers the MapsService RPCs.
type Service struct {
	Valhalla Valhalla
	Cache    RouteCache // nil: no route cache
	Events   Events
	Search   PlaceSearch // nil: only riders' own places (no index built yet)
	Places   Places
	Params   Params
	// ParamSet, when set, is the parameter store (ADR-0018); Params is then unused.
	ParamSet *params.Set[Params]
	Clock    clock.Clock

	data        atomic.Pointer[Data]
	tileVersion atomic.Value // string

	m metrics
}

type metrics struct {
	degraded   metric.Int64Counter
	sparse     metric.Int64Counter
	confidence metric.Float64Histogram
	latency    metric.Float64Histogram
	places     metric.Float64Histogram
	empty      metric.Int64Counter
}

// New returns a service on the given data.
func New(s *Service, d Data) *Service {
	s.SetData(d)
	s.tileVersion.Store("unknown")
	m := otel.Meter("github.com/h2a26/go/services/maps")
	s.m.degraded, _ = m.Int64Counter("rh_maps_degraded_total", metric.WithDescription("Straight-line fallbacks by RPC"))
	s.m.sparse, _ = m.Int64Counter("rh_maps_trace_too_sparse_total", metric.WithDescription("Traces too sparse to bill"))
	s.m.confidence, _ = m.Float64Histogram("rh_maps_match_confidence", metric.WithDescription("Map-match confidence of billed traces"),
		metric.WithExplicitBucketBoundaries(0.1, 0.3, 0.5, 0.6, 0.7, 0.8, 0.9, 0.95, 1))
	s.m.latency, _ = m.Float64Histogram("rh_maps_valhalla_latency_seconds", metric.WithUnit("s"),
		metric.WithDescription("Valhalla call latency by endpoint"),
		metric.WithExplicitBucketBoundaries(0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10))
	s.m.places, _ = m.Float64Histogram("rh_maps_places_latency_seconds", metric.WithUnit("s"),
		metric.WithDescription("Place index call latency by endpoint and result"),
		metric.WithExplicitBucketBoundaries(0.005, 0.01, 0.025, 0.05, 0.1, 0.15, 0.25, 0.4, 1))
	s.m.empty, _ = m.Int64Counter("rh_maps_places_empty_total", metric.WithDescription("Searches with no result, by language"))
	return s
}

// SetData swaps in reloaded zones and tolls.
func (s *Service) SetData(d Data) { s.data.Store(&d) }

// SetTileVersion records the tile set Valhalla serves (from its /status).
func (s *Service) SetTileVersion(v string) { s.tileVersion.Store(v) }

func (s *Service) versions() *mapsv1.Versions {
	return &mapsv1.Versions{TileVersion: s.tileVersion.Load().(string), SpeedVersion: "none", EtaModelVersion: s.params().ETAModelVersion}
}

func (s *Service) observe(ctx context.Context, endpoint string, start time.Time) {
	s.m.latency.Record(ctx, time.Since(start).Seconds(), metric.WithAttributes(attribute.String("endpoint", endpoint)))
}

func point(ll *commonv1.LatLng) (geo.Point, error) {
	if ll == nil {
		return geo.Point{}, apperr.New(apperr.Invalid, "", "point is required")
	}
	p := geo.FromE7(ll.GetLatE7(), ll.GetLngE7())
	if p.Lat < -90 || p.Lat > 90 || p.Lng < -180 || p.Lng > 180 || (p.Lat == 0 && p.Lng == 0) {
		return geo.Point{}, apperr.New(apperr.Invalid, "", "point is out of range")
	}
	return p, nil
}

func costing(c string) (string, error) {
	switch c {
	case "", "auto":
		return "auto", nil
	}
	return "", apperr.New(apperr.Invalid, "", fmt.Sprintf("costing %q is not offered", c)) // two-wheelers wait for REG-07
}

// noRoute reports a Valhalla answer that there is no route, as opposed to an outage.
func noRoute(err error) bool {
	var ve *valhalla.Error
	return errors.As(err, &ve) && ve.Status >= 400 && ve.Status < 500 && ve.Status != http.StatusTooManyRequests
}

// Route answers MapsService.Route.
func (s *Service) Route(ctx context.Context, req *mapsv1.RouteRequest) (*mapsv1.RouteResponse, error) {
	cost, err := costing(req.GetCosting())
	if err != nil {
		return nil, err
	}
	from, err := point(req.GetOrigin())
	if err != nil {
		return nil, err
	}
	to, err := point(req.GetDestination())
	if err != nil {
		return nil, err
	}
	pts := []geo.Point{from}
	for _, w := range req.GetWaypoints() {
		p, err := point(w)
		if err != nil {
			return nil, err
		}
		pts = append(pts, p)
	}
	pts = append(pts, to)
	depart := s.Clock.Now()
	if ms := req.GetDepartAtMs(); ms > 0 {
		depart = time.UnixMilli(ms)
	}
	p := s.params()
	band := p.band(depart)
	opts := valhalla.RouteOptions{Heading: heading(req), Maneuvers: req.GetTurns() && p.TurnsEnabled}

	key := ""
	// A car's direction and its turns are for one car at one moment: not cached (TSD §5.8).
	if s.Cache != nil && len(pts) == 2 && opts.Heading == nil && !opts.Maneuvers {
		key = routeKey(cost, from, to, depart)
		if b, ok, err := s.Cache.Get(ctx, key); err == nil && ok {
			var r mapsv1.RouteResponse
			if proto.Unmarshal(b, &r) == nil {
				return &r, nil
			}
		}
	}

	ask := func() (*valhalla.RouteResult, error) {
		rctx, cancel := engineContext(ctx, p.RouteTimeout)
		defer cancel()
		defer s.observe(ctx, "route", time.Now())
		return s.Valhalla.RouteWith(rctx, pts, cost, opts)
	}
	res, err := ask()
	if noRoute(err) && opts.Heading != nil { // no road that way near the car
		opts.Heading = nil
		res, err = ask()
	}
	if noRoute(err) {
		return nil, apperr.New(apperr.FailedPrecondition, ReasonNoRoute, "no route between the points")
	}
	if err != nil {
		s.m.degraded.Add(ctx, 1, metric.WithAttributes(attribute.String("rpc", "Route")))
		slog.WarnContext(ctx, "route falls back to straight line: Valhalla unavailable", obs.Err(err))
		return s.straightRoute(pts), nil
	}
	p50 := res.TimeS * band.Multiplier
	out := &mapsv1.RouteResponse{
		DistanceM: int32(math.Round(res.LengthKm * 1000)), DurationS: int32(math.Round(res.TimeS)),
		EtaP50S: int32(math.Round(p50)), EtaP90S: int32(math.Round(p50 * band.P90Factor)),
		Polyline: geo.EncodePolyline(res.Shape, 6), Confidence: band.Confidence, Versions: s.versions(),
		Turns: turns(res.Maneuvers),
	}
	if tolls := s.data.Load().Tolls; res.HasToll && !tolls.Empty() {
		wctx, cancel := engineContext(ctx, s.params().RouteTimeout)
		start := time.Now()
		edges, err := s.Valhalla.EdgeWalk(wctx, res.Shape, cost)
		s.observe(ctx, "edge_walk", start)
		cancel()
		if err != nil {
			// The quote goes out without tolls rather than not at all; the fare gets them
			// from the matched trace.
			slog.WarnContext(ctx, "route tolls unknown: edge walk failed", obs.Err(err))
		}
		for _, c := range tolls.Charges(edges) {
			out.Tolls = append(out.Tolls, &mapsv1.TollCharge{EntryPlazaId: c.Entry, ExitPlazaId: c.Exit})
		}
	}
	if key != "" {
		if b, err := proto.Marshal(out); err == nil {
			if err := s.Cache.Put(ctx, key, b, s.params().RouteCacheTTL); err != nil {
				slog.WarnContext(ctx, "route cache write failed", obs.Err(err))
			}
		}
	}
	return out, nil
}

// answerReserve is the part of the caller's time that the engine never gets. Without it a slow engine used up the
// caller's deadline as well, and the straight line was worked out for nobody: pricing, which waits 120 ms, had no quote
// instead of a range.
const answerReserve = 20 * time.Millisecond

// engineContext is for a call to the engine that has a fallback: it ends after timeout, and early enough to send the
// fallback to a caller who waits for less.
func engineContext(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if end, ok := ctx.Deadline(); ok {
		timeout = min(timeout, time.Until(end)-answerReserve)
	}
	return context.WithTimeout(ctx, timeout)
}

// routeKey is rt:{costing}:{o_cell12}:{d_cell12}:{15-min bucket} (TSD §3). Cells of about 20 m:
// the apps draw the line, so it must not start or end at a neighbour's door.
func routeKey(cost string, from, to geo.Point, at time.Time) string {
	cell := func(p geo.Point) string {
		c, err := h3.LatLngToCell(h3.LatLng{Lat: p.Lat, Lng: p.Lng}, 12)
		if err != nil {
			return "x"
		}
		return c.String()
	}
	return fmt.Sprintf("rt:%s:%s:%s:%d", cost, cell(from), cell(to), at.Unix()/900)
}

// speedMps is the fallback speed of the city p is in.
func (s *Service) speedMps(p geo.Point) float64 {
	kmh := s.params().DefaultSpeedKmh
	if c, ok := s.data.Load().Index.CityAt(p); ok && c.SpeedKmh > 0 {
		kmh = c.SpeedKmh
	}
	return kmh / 3.6
}

// straightRoute is the TSD §6 fallback: straight line × road factor at the city speed.
func (s *Service) straightRoute(pts []geo.Point) *mapsv1.RouteResponse {
	var d float64
	for i := 1; i < len(pts); i++ {
		d += geo.Distance(pts[i-1], pts[i]) * s.params().RoadFactor
	}
	dur := d / s.speedMps(pts[0])
	return &mapsv1.RouteResponse{DistanceM: int32(math.Round(d)), DurationS: int32(math.Round(dur)),
		EtaP50S: int32(math.Round(dur)), EtaP90S: int32(math.Round(dur * 1.5)), Polyline: geo.EncodePolyline(pts, 6),
		Degraded: true, Versions: s.versions()}
}

// Matrix answers MapsService.Matrix.
func (s *Service) Matrix(ctx context.Context, req *mapsv1.MatrixRequest) (*mapsv1.MatrixResponse, error) {
	cost, err := costing(req.GetCosting())
	if err != nil {
		return nil, err
	}
	ns, nt := len(req.GetSources()), len(req.GetTargets())
	if ns == 0 || nt == 0 || ns*nt > s.params().MaxMatrix || (ns > 1 && nt > 1) {
		return nil, apperr.New(apperr.Invalid, "", fmt.Sprintf("matrix must be 1 × n or n × 1 with n ≤ %d", s.params().MaxMatrix))
	}
	src := make([]geo.Point, ns)
	for i, p := range req.GetSources() {
		if src[i], err = point(p); err != nil {
			return nil, err
		}
	}
	dst := make([]geo.Point, nt)
	for i, p := range req.GetTargets() {
		if dst[i], err = point(p); err != nil {
			return nil, err
		}
	}
	mult := s.params().band(s.Clock.Now()).Multiplier
	mctx, cancel := engineContext(ctx, s.params().MatrixTimeout)
	start := time.Now()
	res, err := s.Valhalla.Matrix(mctx, src, dst, cost)
	s.observe(ctx, "sources_to_targets", start)
	cancel()
	out := &mapsv1.MatrixResponse{Versions: s.versions()}
	if err != nil {
		s.m.degraded.Add(ctx, 1, metric.WithAttributes(attribute.String("rpc", "Matrix")))
		slog.WarnContext(ctx, "matrix falls back to straight line: Valhalla unavailable", obs.Err(err))
		out.Degraded = true
		for _, a := range src {
			for _, b := range dst {
				d := geo.Distance(a, b) * s.params().RoadFactor
				out.DistancesM = append(out.DistancesM, int32(math.Round(d)))
				out.DurationsS = append(out.DurationsS, int32(math.Round(d/s.speedMps(b))))
			}
		}
		return out, nil
	}
	for i := range src {
		for j := range dst {
			dur, dist := int32(-1), int32(-1)
			if i < len(res.Durations) && j < len(res.Durations[i]) && res.Durations[i][j] >= 0 {
				dur = int32(math.Round(res.Durations[i][j] * mult))
				dist = int32(math.Round(res.Distances[i][j] * 1000))
			}
			out.DurationsS, out.DistancesM = append(out.DurationsS, dur), append(out.DistancesM, dist)
		}
	}
	return out, nil
}

// MatchTrace answers MapsService.MatchTrace. Positions are never logged (TSD §10).
func (s *Service) MatchTrace(ctx context.Context, req *mapsv1.MatchTraceRequest) (*mapsv1.MatchTraceResponse, error) {
	cost, err := costing(req.GetCosting())
	if err != nil {
		return nil, err
	}
	if req.GetTripId() == "" {
		return nil, apperr.New(apperr.Invalid, "", "trip_id is required")
	}
	pts := make([]mapmatch.Point, 0, len(req.GetPoints()))
	for _, tp := range req.GetPoints() {
		p, err := point(tp.GetPosition())
		if err != nil {
			return nil, err
		}
		pts = append(pts, mapmatch.Point{Point: p, T: time.UnixMilli(tp.GetAtMs()), AccuracyM: float64(tp.GetAccuracyM())})
	}
	params := s.params().Match
	params.Costing = cost
	tolls := s.data.Load().Tolls
	mctx, cancel := context.WithTimeout(ctx, s.params().MatchTimeout)
	start := time.Now()
	o := mapmatch.Match(mctx, s.Valhalla, pts, params, tolls)
	s.observe(ctx, "trace_attributes", start)
	cancel()
	switch o.Status {
	case "TRACE_TOO_SPARSE":
		s.m.sparse.Add(ctx, 1)
		return nil, apperr.New(apperr.FailedPrecondition, ReasonTraceTooSparse,
			fmt.Sprintf("trace too sparse to bill: %d points, largest gap %.0f m", o.Points, o.MaxGapM))
	case "MATCH_FAILED":
		if noRoute(o.Err) {
			return nil, apperr.New(apperr.FailedPrecondition, ReasonNoMatch, "the trace matches no road")
		}
		return nil, apperr.Wrap(apperr.Unavailable, ReasonProviderUnavailable, o.Err)
	}
	s.m.confidence.Record(ctx, o.Confidence)
	out := &mapsv1.MatchTraceResponse{
		MatchedDistanceM: int32(math.Round(o.MatchedKm * 1000)), MatchedDurationS: int32(math.Round(o.DurationS)),
		Confidence: o.Confidence, RawDistanceM: int32(math.Round(o.RawKm * 1000)), Versions: s.versions(),
	}
	for _, c := range o.Charges {
		if c.Unpaired() {
			continue // the trace ended on a closed highway: nothing to charge
		}
		out.Tolls = append(out.Tolls, &mapsv1.TollCharge{EntryPlazaId: c.Entry, ExitPlazaId: c.Exit, AtMs: c.At.UnixMilli()})
	}
	slog.InfoContext(ctx, "trace matched", obs.TripID(req.GetTripId()), "points", o.Points, "chunks", o.Chunks,
		"matched_m", out.MatchedDistanceM, "raw_m", out.RawDistanceM, "confidence", math.Round(o.Confidence*1000)/1000,
		"tolls", len(out.Tolls))
	if s.Events != nil {
		e := &mapsv1.TraceMatched{TripId: req.GetTripId(), MatchedDistanceM: out.MatchedDistanceM, Confidence: o.Confidence,
			Versions: out.Versions, MatchedAtMs: s.Clock.Now().UnixMilli()}
		for _, seg := range o.Segments {
			e.Segments = append(e.Segments, &mapsv1.MatchedSegment{WayId: seg.WayID, LengthM: int32(math.Round(seg.LengthM)),
				EntryAtMs: seg.At.UnixMilli()})
		}
		s.Events.TraceMatched(ctx, e)
	}
	return out, nil
}

// LookupZones answers MapsService.LookupZones.
func (s *Service) LookupZones(_ context.Context, req *mapsv1.LookupZonesRequest) (*mapsv1.LookupZonesResponse, error) {
	if n := len(req.GetPoints()); n == 0 || n > 10 {
		return nil, apperr.New(apperr.Invalid, "", "1 to 10 points")
	}
	ix := s.data.Load().Index
	out := &mapsv1.LookupZonesResponse{ZonesVersion: ix.Version()}
	for _, ll := range req.GetPoints() {
		p, err := point(ll)
		if err != nil {
			return nil, err
		}
		r := ix.Lookup(p)
		pz := &mapsv1.PointZones{City: r.City, InServiceArea: r.InServiceArea, DispatchRegion: int32(r.Region)}
		for _, z := range r.Zones {
			pz.Zones = append(pz.Zones, &mapsv1.Zone{Id: z.ID, Kind: z.Kind})
		}
		out.Results = append(out.Results, pz)
	}
	return out, nil
}

// ListCityCells answers MapsService.ListCityCells.
func (s *Service) ListCityCells(_ context.Context, req *mapsv1.ListCityCellsRequest) (*mapsv1.ListCityCellsResponse, error) {
	res := int(req.GetResolution())
	if res < 5 || res > 9 {
		return nil, apperr.New(apperr.Invalid, "", "resolution must be 5..9")
	}
	cells, err := s.data.Load().Index.Cells(req.GetCity(), res)
	if errors.Is(err, zones.ErrNoCity) {
		return nil, apperr.New(apperr.NotFound, ReasonUnknownCity, fmt.Sprintf("no city %q", req.GetCity()))
	}
	if err != nil {
		return nil, err
	}
	return &mapsv1.ListCityCellsResponse{Cells: cells}, nil
}

// params is the active parameter set: the store's when there is one, else Params. Read
// it once per decision so the decision and the version it records agree.
func (s *Service) params() Params {
	if s.ParamSet != nil {
		return s.ParamSet.Value()
	}
	return s.Params
}
