package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	commonv1 "github.com/h2a26/go/gen/rh/common/v1"
	mapsv1 "github.com/h2a26/go/gen/rh/maps/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/clock"
	"github.com/h2a26/go/internal/geo"
	"github.com/h2a26/go/internal/mapmatch"
	"github.com/h2a26/go/internal/valhalla"
	"github.com/h2a26/go/internal/valhallafake"
	"github.com/h2a26/go/services/maps/internal/zones"
)

var (
	klcc    = geo.Point{Lat: 3.1579, Lng: 101.7123}
	merdeka = geo.Point{Lat: 3.1390, Lng: 101.6869}
	// Tuesday 2026-12-08 08:30 MYT (peak) and 13:00 MYT (off-peak).
	peak    = time.Date(2026, 12, 8, 0, 30, 0, 0, time.UTC)
	offPeak = time.Date(2026, 12, 8, 5, 0, 0, 0, time.UTC)
)

func ll(p geo.Point) *commonv1.LatLng {
	return &commonv1.LatLng{LatE7: geo.E7(p.Lat), LngE7: geo.E7(p.Lng)}
}

func square(c geo.Point, half float64) zones.MultiPolygon {
	return zones.MultiPolygon{{zones.Ring{{Lat: c.Lat - half, Lng: c.Lng - half}, {Lat: c.Lat - half, Lng: c.Lng + half},
		{Lat: c.Lat + half, Lng: c.Lng + half}, {Lat: c.Lat + half, Lng: c.Lng - half}, {Lat: c.Lat - half, Lng: c.Lng - half}}}}
}

type events struct {
	mu  sync.Mutex
	got []*mapsv1.TraceMatched
}

func (e *events) TraceMatched(_ context.Context, m *mapsv1.TraceMatched) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.got = append(e.got, m)
}

type memCache struct{ m map[string][]byte }

func (c *memCache) Get(_ context.Context, k string) ([]byte, bool, error) {
	v, ok := c.m[k]
	return v, ok, nil
}
func (c *memCache) Put(_ context.Context, k string, v []byte, _ time.Duration) error {
	c.m[k] = v
	return nil
}

func newService(v Valhalla, at time.Time, tolls *mapmatch.Tolls) (*Service, *events) {
	ev := &events{}
	ix := zones.New(zones.Data{Cities: []zones.City{{Code: "KUL", SpeedKmh: 20, Area: square(merdeka, 0.5)}}, Version: "z1"})
	s := New(&Service{Valhalla: v, Events: ev, Params: DefaultParams(), Clock: clock.NewFake(at)}, Data{Index: ix, Tolls: tolls})
	s.SetTileVersion("t1")
	return s, ev
}

func fakeValhalla(t *testing.T) *valhalla.Client {
	srv := httptest.NewServer(&valhallafake.Server{})
	t.Cleanup(srv.Close)
	return valhalla.NewClient(srv.URL, 4)
}

func TestRouteETABandsByHour(t *testing.T) {
	v := fakeValhalla(t)
	req := &mapsv1.RouteRequest{Origin: ll(klcc), Destination: ll(merdeka)}
	off, _ := newService(v, offPeak, nil)
	a, err := off.Route(context.Background(), req)
	if err != nil || a.Degraded || a.DistanceM == 0 || a.EtaP50S != a.DurationS || a.Confidence != 0.75 ||
		a.GetVersions().GetTileVersion() != "t1" || a.Polyline == "" {
		t.Fatalf("off-peak %+v %v", a, err)
	}
	pk, _ := newService(v, peak, nil)
	b, _ := pk.Route(context.Background(), req)
	if b.EtaP50S <= a.EtaP50S || b.Confidence >= 0.6 || b.EtaP90S <= b.EtaP50S {
		t.Fatalf("peak %+v vs off-peak %+v", b, a)
	}
}

func TestRouteFallsBackWhenValhallaIsDown(t *testing.T) {
	srv := httptest.NewServer(&valhallafake.Server{})
	srv.Close()
	s, _ := newService(valhalla.NewClient(srv.URL, 1), offPeak, nil)
	r, err := s.Route(context.Background(), &mapsv1.RouteRequest{Origin: ll(klcc), Destination: ll(merdeka)})
	if err != nil || !r.Degraded || r.Confidence != 0 {
		t.Fatalf("%+v %v", r, err)
	}
	// 3.4 km straight × 1.3 at the city's 20 km/h.
	if want := geo.Distance(klcc, merdeka) * 1.3; float64(r.DistanceM) < want-1 || float64(r.DistanceM) > want+1 ||
		r.DurationS != int32(float64(r.DistanceM)/(20/3.6)+0.5) {
		t.Fatalf("%+v", r)
	}
	m, err := s.Matrix(context.Background(), &mapsv1.MatrixRequest{Sources: []*commonv1.LatLng{ll(klcc)}, Targets: []*commonv1.LatLng{ll(merdeka)}})
	if err != nil || !m.Degraded || len(m.DurationsS) != 1 || m.DurationsS[0] <= 0 {
		t.Fatalf("%+v %v", m, err)
	}
}

// Pricing waits 120 ms for a route. An engine that takes longer must not use up that time: the straight line has to
// arrive before the caller stops listening, or there is no price at all.
func TestTheFallbackArrivesBeforeTheCallerGivesUp(t *testing.T) {
	over := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-over }))
	defer func() { close(over); srv.Close() }()
	s, _ := newService(valhalla.NewClient(srv.URL, 4), offPeak, nil)
	waits := func() context.Context {
		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
		t.Cleanup(cancel)
		return ctx
	}

	ctx := waits()
	r, err := s.Route(ctx, &mapsv1.RouteRequest{Origin: ll(klcc), Destination: ll(merdeka)})
	if err != nil || !r.Degraded || ctx.Err() != nil {
		t.Fatalf("route %+v %v, caller: %v", r, err, ctx.Err())
	}
	ctx = waits()
	m, err := s.Matrix(ctx, &mapsv1.MatrixRequest{Sources: []*commonv1.LatLng{ll(klcc)}, Targets: []*commonv1.LatLng{ll(merdeka)}})
	if err != nil || !m.Degraded || ctx.Err() != nil {
		t.Fatalf("matrix %+v %v, caller: %v", m, err, ctx.Err())
	}
}

// stub answers like Valhalla for a toll route.
type stub struct {
	Valhalla
	routeErr error
	calls    int
	asked    valhalla.RouteOptions
}

func (s *stub) RouteWith(_ context.Context, _ []geo.Point, _ string, o valhalla.RouteOptions) (*valhalla.RouteResult, error) {
	s.calls++
	s.asked = o
	if s.routeErr != nil {
		return nil, s.routeErr
	}
	return &valhalla.RouteResult{LengthKm: 64, TimeS: 2600, HasToll: true, Shape: []geo.Point{klcc, merdeka}}, nil
}

func (s *stub) EdgeWalk(context.Context, []geo.Point, string) ([]valhalla.Edge, error) {
	return []valhalla.Edge{{WayID: 1}, {WayID: 7, Toll: true}, {WayID: 8, Toll: true}, {WayID: 9, Toll: true}, {WayID: 2}}, nil
}

func TestRouteTollsAndNoRoute(t *testing.T) {
	tolls, _ := mapmatch.NewTolls([]mapmatch.Plaza{
		{ID: "SGB", Network: "PLUS", Closed: true, WayIDs: []int64{7}},
		{ID: "NIL", Network: "PLUS", Closed: true, WayIDs: []int64{9}},
		{ID: "XX", Network: "KESAS", WayIDs: []int64{99}},
	})
	st := &stub{}
	s, _ := newService(st, offPeak, tolls)
	r, err := s.Route(context.Background(), &mapsv1.RouteRequest{Origin: ll(klcc), Destination: ll(merdeka)})
	if err != nil || len(r.Tolls) != 1 || r.Tolls[0].EntryPlazaId != "SGB" || r.Tolls[0].ExitPlazaId != "NIL" {
		t.Fatalf("%+v %v", r, err)
	}
	st.routeErr = &valhalla.Error{Status: 400, Code: 442, Message: "No path could be found"}
	if _, err := s.Route(context.Background(), &mapsv1.RouteRequest{Origin: ll(klcc), Destination: ll(merdeka)}); apperr.ReasonOf(err) != ReasonNoRoute {
		t.Fatal(err)
	}
	if _, err := s.Route(context.Background(), &mapsv1.RouteRequest{Origin: ll(klcc), Destination: ll(merdeka), Costing: "bicycle"}); apperr.KindOf(err) != apperr.Invalid {
		t.Fatal(err)
	}
}

func TestRouteCache(t *testing.T) {
	st := &stub{}
	s, _ := newService(st, offPeak, nil)
	s.Cache = &memCache{m: map[string][]byte{}}
	req := &mapsv1.RouteRequest{Origin: ll(klcc), Destination: ll(merdeka)}
	a, _ := s.Route(context.Background(), req)
	b, err := s.Route(context.Background(), req)
	if err != nil || st.calls != 1 || a.DistanceM != b.DistanceM {
		t.Fatalf("calls %d: %v", st.calls, err)
	}
	// The apps draw the line, so a point 60 m away is another route (MAP-3a).
	if _, err := s.Route(context.Background(), &mapsv1.RouteRequest{Origin: ll(geo.Offset(klcc, 90, 60)), Destination: ll(merdeka)}); err != nil || st.calls != 2 {
		t.Fatalf("a neighbour got the cached line: calls %d, %v", st.calls, err)
	}
}

func TestMatrixShapeAndMultiplier(t *testing.T) {
	v := fakeValhalla(t)
	s, _ := newService(v, peak, nil)
	two := []*commonv1.LatLng{ll(klcc), ll(merdeka)}
	if _, err := s.Matrix(context.Background(), &mapsv1.MatrixRequest{Sources: two, Targets: two}); apperr.KindOf(err) != apperr.Invalid {
		t.Fatal("2 × 2 accepted", err)
	}
	m, err := s.Matrix(context.Background(), &mapsv1.MatrixRequest{Sources: two, Targets: []*commonv1.LatLng{ll(geo.Offset(merdeka, 0, 2000))}})
	if err != nil || m.Degraded || len(m.DurationsS) != 2 || m.DurationsS[0] <= 0 || m.DistancesM[1] <= 0 {
		t.Fatalf("%+v %v", m, err)
	}
	off, _ := newService(v, offPeak, nil)
	o, _ := off.Matrix(context.Background(), &mapsv1.MatrixRequest{Sources: two, Targets: []*commonv1.LatLng{ll(geo.Offset(merdeka, 0, 2000))}})
	if m.DurationsS[0] <= o.DurationsS[0] {
		t.Fatalf("peak %v not above off-peak %v", m.DurationsS, o.DurationsS)
	}
}

func TestMatchTrace(t *testing.T) {
	road := geo.Densify([]geo.Point{merdeka, geo.Offset(merdeka, 90, 6000)}, 50)
	srv := httptest.NewServer(&valhallafake.Server{Road: road})
	defer srv.Close()
	s, ev := newService(valhalla.NewClient(srv.URL, 2), offPeak, nil)
	t0 := offPeak.Add(-12 * time.Minute)
	var pts []*mapsv1.TracePoint
	for i := 0; i <= 360; i++ { // every 2 s for 12 min at 30 km/h
		p := geo.Lerp(road[0], road[len(road)-1], float64(i)/360)
		pts = append(pts, &mapsv1.TracePoint{Position: ll(p), AtMs: t0.Add(time.Duration(2*i) * time.Second).UnixMilli(), AccuracyM: 5})
	}
	r, err := s.MatchTrace(context.Background(), &mapsv1.MatchTraceRequest{TripId: "t1", Points: pts})
	if err != nil || r.MatchedDistanceM < 5950 || r.MatchedDistanceM > 6050 || r.MatchedDurationS != 720 || r.Confidence < 0.9 {
		t.Fatalf("%+v %v", r, err)
	}
	if len(ev.got) != 1 || ev.got[0].TripId != "t1" || len(ev.got[0].Segments) == 0 {
		t.Fatalf("events %+v", ev.got)
	}
	if _, err := s.MatchTrace(context.Background(), &mapsv1.MatchTraceRequest{TripId: "t2", Points: pts[:1]}); apperr.ReasonOf(err) != ReasonTraceTooSparse {
		t.Fatal(err)
	}
}

func TestLookupZonesAndCells(t *testing.T) {
	s, _ := newService(&stub{}, offPeak, nil)
	r, err := s.LookupZones(context.Background(), &mapsv1.LookupZonesRequest{Points: []*commonv1.LatLng{ll(klcc), ll(geo.Point{Lat: 1.3, Lng: 103.8})}})
	if err != nil || len(r.Results) != 2 || !r.Results[0].InServiceArea || r.Results[1].InServiceArea || r.ZonesVersion != "z1" {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := s.ListCityCells(context.Background(), &mapsv1.ListCityCellsRequest{City: "SIN", Resolution: 7}); apperr.KindOf(err) != apperr.NotFound {
		t.Fatal(err)
	}
	c, err := s.ListCityCells(context.Background(), &mapsv1.ListCityCellsRequest{City: "KUL", Resolution: 7})
	if err != nil || len(c.Cells) < 100 {
		t.Fatal(len(c.GetCells()), err)
	}
}
