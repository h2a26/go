package app

import (
	"context"
	"errors"
	"math/rand/v2"
	"slices"
	"time"

	"google.golang.org/protobuf/proto"

	commonv1 "github.com/h2a26/go/gen/rh/common/v1"
	locationv1 "github.com/h2a26/go/gen/rh/location/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/driverstate"
	"github.com/h2a26/go/services/location/internal/domain"
	"github.com/h2a26/go/services/location/internal/geo"
)

// Candidate is a driver found near a point.
type Candidate struct {
	driverstate.Position
	DistanceM float64
}

// NearbyQuery is a Nearby request with defaults applied by the caller of Nearby.
type NearbyQuery struct {
	Point    geo.Point
	Tier     string
	Limit    int
	MaxAge   time.Duration
	RadiusM  float64
	CashOnly bool
}

// ring schedule: the TSD's k = 1..4, then wider steps for the rest of the radius cap.
// DSP-P-03 allows 6 km, about k = 23 at res 9, so k <= 4 alone (about 1 km) would
// miss drivers dispatch is allowed to offer.
var ringSteps = []int{1, 2, 3, 4, 6, 9, 13, 18, 24, 32, 44, 60, 80}

// gather reads cell sets ring by ring around pt and keeps the drivers accept likes,
// until enough says the drivers already found within the cover of the rings read are
// enough, or the radius is covered. The cell sets are a hint; each driver's hash is the
// truth, so distance is computed from the hash and a stale set member costs only a read.
func (s *Service) gather(ctx context.Context, pt geo.Point, maxAge time.Duration, radiusM float64,
	accept func(driverstate.Position) bool, enough func(found []Candidate, coverM float64) bool) ([]Candidate, int, error) {
	now := s.now()
	kMax := geo.RingsFor(radiusM)
	seen := map[string]bool{}
	var found []Candidate
	read, k := -1, 0
	for _, step := range ringSteps {
		k = min(step, kMax)
		rings, err := geo.Rings(pt, k)
		if err != nil {
			return nil, 0, apperr.Wrap(apperr.Invalid, "", err)
		}
		var cells []string
		for _, r := range rings[read+1:] {
			cells = append(cells, r...)
		}
		read = k
		members, err := s.Index.CellMembers(ctx, cells, now.Add(-maxAge))
		if err != nil {
			return nil, 0, apperr.Wrap(apperr.Unavailable, "", err)
		}
		var ids []string
		for _, ms := range members {
			for _, id := range ms {
				if !seen[id] {
					seen[id] = true
					ids = append(ids, id)
				}
			}
		}
		ps, err := s.Index.Positions(ctx, ids)
		if err != nil {
			return nil, 0, apperr.Wrap(apperr.Unavailable, "", err)
		}
		for _, p := range ps {
			if !p.HasPosition() || now.Sub(p.At) > maxAge || p.SuspectUntil.After(now) || !accept(p) {
				continue
			}
			d := geo.DistanceM(pt, geo.Point{LatE7: p.LatE7, LngE7: p.LngE7})
			if d <= radiusM {
				found = append(found, Candidate{p, d})
			}
		}
		if k >= kMax || enough(found, geo.RingCoverM(k)) {
			break
		}
	}
	slices.SortFunc(found, func(a, b Candidate) int {
		switch {
		case a.DistanceM < b.DistanceM:
			return -1
		case a.DistanceM > b.DistanceM:
			return 1
		}
		return 0
	})
	return found, k, nil
}

func within(found []Candidate, coverM float64, ok func(Candidate) bool) int {
	n := 0
	for _, c := range found {
		if c.DistanceM <= coverM && ok(c) {
			n++
		}
	}
	return n
}

// Nearby returns the available drivers of a tier nearest a point (TSD §5.2): fresh,
// not suspect, cash-accepting if asked, within the radius, nearest first.
func (s *Service) Nearby(ctx context.Context, q NearbyQuery) ([]Candidate, int, error) {
	if !q.Point.Valid() || q.Tier == "" {
		return nil, 0, apperr.New(apperr.Invalid, "", "nearby needs a valid point and a tier")
	}
	reg := s.types()
	if !reg.Active(q.Tier) {
		return nil, 0, nil // a type this registry does not have matches no driver (SVC-BR-09)
	}
	accept := func(p driverstate.Position) bool {
		return p.State == driverstate.Available && reg.Has(p.TierMask, q.Tier) && (!q.CashOnly || p.CashOK)
	}
	found, k, err := s.gather(ctx, q.Point, q.MaxAge, q.RadiusM, accept, func(f []Candidate, cover float64) bool {
		return within(f, cover, func(Candidate) bool { return true }) >= q.Limit
	})
	if err != nil {
		return nil, 0, err
	}
	if len(found) > q.Limit {
		found = found[:q.Limit]
	}
	s.m.candidates.Record(ctx, int64(len(found)))
	return found, k, nil
}

// NearbySupply returns, per tier, the nearest available drivers (pricing's pickup ETA).
func (s *Service) NearbySupply(ctx context.Context, pt geo.Point, tiers []string, perTier int, radiusM float64) (map[string][]Candidate, error) {
	if !pt.Valid() {
		return nil, apperr.New(apperr.Invalid, "", "nearby supply needs a valid point")
	}
	reg := s.types()
	if len(tiers) == 0 {
		tiers = reg.IDs()
	}
	tiers = slices.DeleteFunc(slices.Clone(tiers), func(t string) bool { return !reg.Active(t) })
	mask := reg.Mask(tiers...)
	if mask == 0 {
		return map[string][]Candidate{}, nil // no type this registry has: no supply (SVC-BR-09)
	}
	accept := func(p driverstate.Position) bool { return p.State == driverstate.Available && p.TierMask&mask != 0 }
	found, _, err := s.gather(ctx, pt, s.Params.FreshFor, radiusM, accept, func(f []Candidate, cover float64) bool {
		for _, t := range tiers {
			if within(f, cover, func(c Candidate) bool { return reg.Has(c.TierMask, t) }) < perTier {
				return false
			}
		}
		return true
	})
	if err != nil {
		return nil, err
	}
	out := map[string][]Candidate{}
	for _, t := range tiers {
		for _, c := range found {
			if reg.Has(c.TierMask, t) && len(out[t]) < perTier {
				out[t] = append(out[t], c)
			}
		}
	}
	return out, nil
}

// Position returns a driver's latest indexed position.
func (s *Service) Position(ctx context.Context, driverID string) (driverstate.Position, error) {
	ps, err := s.Index.Positions(ctx, []string{driverID})
	if err != nil {
		return driverstate.Position{}, apperr.Wrap(apperr.Unavailable, "", err)
	}
	if !ps[0].HasPosition() {
		return driverstate.Position{}, apperr.New(apperr.NotFound, "NO_POSITION", "no live position for the driver")
	}
	return ps[0], nil
}

// Trace returns a trip's trace sorted by seq, waiting up to wait for untilSeq (the trip
// finaliser waits for TripCompleted.final_seq, TSD §5.3). complete is false when the
// wait ran out first.
func (s *Service) Trace(ctx context.Context, tripID string, untilSeq uint64, wait time.Duration) ([]domain.TracePoint, uint64, bool, error) {
	wait = min(wait, s.Params.TraceMaxWait)
	if untilSeq > 0 && wait > 0 {
		wctx, cancel := context.WithTimeout(ctx, wait)
		_, err := s.Traces.WaitTraceHigh(wctx, tripID, untilSeq)
		cancel()
		if err != nil && !errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			return nil, 0, false, apperr.Wrap(apperr.Unavailable, "", err)
		}
	}
	pts, hi, err := s.Traces.Trace(ctx, tripID)
	if err != nil {
		return nil, 0, false, apperr.Wrap(apperr.Unavailable, "", err)
	}
	return domain.SortTrace(pts), hi, hi >= untilSeq, nil
}

// Viewport returns the jittered, anonymous markers for a res-8 cell (TSD §5.6), from
// vp8:{cell}:{tier} when cached. On a miss one caller builds it under a 2 s lock; the
// others poll the cache briefly, then build without caching rather than show nothing.
func (s *Service) Viewport(ctx context.Context, cell8, tier string) (*locationv1.Viewport, error) {
	if !geo.ValidCell(cell8, geo.ResViewport) || tier == "" {
		return nil, apperr.New(apperr.Invalid, "", "viewport needs an H3 res-8 cell and a tier")
	}
	if !s.types().Active(tier) {
		return &locationv1.Viewport{}, nil // matches no driver (SVC-BR-09)
	}
	if v, ok, err := s.cachedViewport(ctx, cell8, tier); err != nil || ok {
		return v, err
	}
	locked, err := s.Viewports.LockViewport(ctx, cell8, tier, s.Params.ViewportLock)
	if err != nil {
		return nil, apperr.Wrap(apperr.Unavailable, "", err)
	}
	if !locked {
		for range 4 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(50 * time.Millisecond):
			}
			if v, ok, err := s.cachedViewport(ctx, cell8, tier); err != nil || ok {
				return v, err
			}
		}
	}
	v, err := s.buildViewport(ctx, cell8, tier)
	if err != nil {
		return nil, err
	}
	if locked {
		b, err := proto.Marshal(v)
		if err != nil {
			return nil, err
		}
		if err := s.Viewports.StoreViewport(ctx, cell8, tier, b, s.Params.ViewportTTL); err != nil {
			return nil, apperr.Wrap(apperr.Unavailable, "", err)
		}
	}
	return v, nil
}

func (s *Service) cachedViewport(ctx context.Context, cell8, tier string) (*locationv1.Viewport, bool, error) {
	b, ok, err := s.Viewports.Viewport(ctx, cell8, tier)
	if err != nil {
		return nil, false, apperr.Wrap(apperr.Unavailable, "", err)
	}
	if !ok {
		return nil, false, nil
	}
	v := &locationv1.Viewport{}
	if proto.Unmarshal(b, v) != nil {
		return nil, false, nil //nolint:nilerr // a bad cache entry is rebuilt
	}
	return v, true, nil
}

func (s *Service) buildViewport(ctx context.Context, cell8, tier string) (*locationv1.Viewport, error) {
	now := s.now()
	cells, err := geo.ViewportCells(cell8)
	if err != nil {
		return nil, apperr.Wrap(apperr.Invalid, "", err)
	}
	members, err := s.Index.CellMembers(ctx, cells, now.Add(-s.Params.FreshFor))
	if err != nil {
		return nil, apperr.Wrap(apperr.Unavailable, "", err)
	}
	var ids []string
	for _, ms := range members {
		ids = append(ids, ms...)
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	ps, err := s.Index.Positions(ctx, ids)
	if err != nil {
		return nil, apperr.Wrap(apperr.Unavailable, "", err)
	}
	rnd := rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64()))
	rnd.Shuffle(len(ps), func(i, j int) { ps[i], ps[j] = ps[j], ps[i] })
	v := &locationv1.Viewport{BuiltAtMs: now.UnixMilli()}
	for _, p := range ps {
		if len(v.Vehicles) >= s.Params.ViewportCap {
			break
		}
		if !p.HasPosition() || now.Sub(p.At) > s.Params.FreshFor || p.SuspectUntil.After(now) ||
			p.State != driverstate.Available || !s.types().Has(p.TierMask, tier) {
			continue
		}
		j := geo.Jitter(geo.Point{LatE7: p.LatE7, LngE7: p.LngE7}, s.Params.ViewportJitterM, rnd)
		v.Vehicles = append(v.Vehicles, &locationv1.VehicleMarker{Position: &commonv1.LatLng{LatE7: j.LatE7, LngE7: j.LngE7},
			HeadingDeg: geo.QuantiseHeading(p.HeadingDeg)})
	}
	return v, nil
}
