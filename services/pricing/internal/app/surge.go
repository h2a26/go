package app

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"time"

	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/services/pricing/internal/domain"
	"github.com/h2a26/go/services/pricing/internal/geo"
)

// surgeAt is the multiplier quoting uses for a cell: the latest map this pod has read,
// decayed toward 1.0 when the surge leader has not written for a while (TSD §5.4).
func (s *Service) surgeAt(city, tier, cell string, now time.Time) (int, string) {
	s.surgeMu.RLock()
	m, ok := s.surge[city+"/"+tier]
	s.surgeMu.RUnlock()
	if !ok {
		return 10, ""
	}
	x10, ok := m.Cells[cell]
	if !ok {
		return 10, m.Version
	}
	return domain.Decay(x10, now.Sub(m.At)), m.Version
}

// RefreshSurge reloads the surge maps whose version changed. Quoting pods run it every
// second: one HGET per city and tier, a full read only on a new version.
func (s *Service) RefreshSurge(ctx context.Context) error {
	now := s.now()
	p := s.params()
	for _, city := range slices.Sorted(maps.Keys(p.Cities)) {
		for _, tier := range p.Cities[city].Tiers {
			key := city + "/" + tier
			ver, err := s.Surges.SurgeVersion(ctx, city, tier)
			if err != nil {
				return err
			}
			s.surgeMu.RLock()
			cur, have := s.surge[key]
			s.surgeMu.RUnlock()
			if !have || cur.Version != ver {
				m, err := s.Surges.SurgeMap(ctx, city, tier)
				if err != nil {
					return err
				}
				s.surgeMu.Lock()
				s.surge[key] = m
				s.surgeMu.Unlock()
				cur = m
			}
			if !cur.At.IsZero() {
				s.m.surgeAge.Record(ctx, now.Sub(cur.At).Seconds(), cityTier(city, tier))
			}
		}
	}
	return nil
}

// SurgeCells returns a city and tier's surging cells (multiplier >= 1.1) as quoting sees
// them, for the driver heat map (DRV-FR-12).
func (s *Service) SurgeCells(city, tier string) (SurgeMap, error) {
	if _, ok := s.params().Rule(city, tier); !ok {
		return SurgeMap{}, apperr.New(apperr.Invalid, "", "unknown city or tier")
	}
	s.surgeMu.RLock()
	m := s.surge[city+"/"+tier]
	s.surgeMu.RUnlock()
	now := s.now()
	out := SurgeMap{Version: m.Version, At: m.At, Cells: map[string]int{}}
	for c, x := range m.Cells {
		if d := domain.Decay(x, now.Sub(m.At)); d >= 11 {
			out.Cells[c] = d
		}
	}
	return out, nil
}

// cellsFor is how long a city's cells are reused: a changed service area is seen after it.
const cellsFor = 10 * time.Minute

// cityCells returns a city's res-7 cells and their neighbours. While maps is away the last
// ones stay in use.
func (s *Service) cityCells(ctx context.Context, city string) (cityCells, error) {
	s.cellsMu.Lock()
	defer s.cellsMu.Unlock()
	now := s.now()
	old, ok := s.cells[city]
	if ok && now.Sub(old.at) < cellsFor {
		return old, nil
	}
	cells, err := s.Maps.CityCells(ctx, city)
	if err != nil {
		if ok {
			slog.WarnContext(ctx, "city cells not refreshed; using the last ones", "city", city, obs.Err(err))
			return old, nil
		}
		return cityCells{}, err
	}
	cc := cityCells{at: now, cells: cells, neighbours: map[string][]string{}}
	for _, c := range cells {
		ns, err := geo.Neighbours(c)
		if err != nil {
			return cityCells{}, err
		}
		cc.neighbours[c] = ns
	}
	s.cells[city] = cc
	return cc, nil
}

// SurgeResult summarises one surge interval for a city.
type SurgeResult struct {
	Skipped bool           // no supply sample in the window: the sampler is down, keep the old maps
	Surging map[string]int // tier → cells above 1.0
	Changed map[string]int // tier → cells whose multiplier changed
}

// ComputeSurge runs one surge interval for a city (TSD §5.4) on the elected instance:
// demand and supply per res-7 cell and tier over the window, smoothed with the
// neighbours, through the surge curve, stepped at most ±0.2 from the current map, capped;
// then each tier's map is replaced in one MULTI and SurgeUpdated is produced.
func (s *Service) ComputeSurge(ctx context.Context, cityCode string) (SurgeResult, error) {
	city, ok := s.params().City(cityCode)
	if !ok {
		return SurgeResult{}, apperr.New(apperr.Invalid, "", "unknown city "+cityCode)
	}
	cc, err := s.cityCells(ctx, cityCode)
	if err != nil {
		return SurgeResult{}, err
	}
	now := s.now()
	n := max(1, int(city.SurgeWindow/time.Minute))
	minutes := make([]time.Time, n)
	for i := range n {
		minutes[i] = now.Truncate(time.Minute).Add(-time.Duration(n-1-i) * time.Minute)
	}
	w, err := s.Surges.ReadWindow(ctx, cc.cells, minutes)
	if err != nil {
		return SurgeResult{}, err
	}
	// Location writes only cells that have drivers, so a minute with no sample anywhere
	// in the city means the sampler did not run; averaging it in would fake a shortage.
	sampled := map[int64]bool{}
	for _, byMin := range w.Supply {
		for m := range byMin {
			sampled[m] = true
		}
	}
	if len(sampled) == 0 {
		slog.WarnContext(ctx, "surge skipped: no supply samples in the window", obs.City(cityCode))
		return SurgeResult{Skipped: true}, nil
	}
	emergency, err := s.Surges.EmergencyCap(ctx, cityCode)
	if err != nil {
		return SurgeResult{}, err
	}
	res := SurgeResult{Surging: map[string]int{}, Changed: map[string]int{}}
	ver := strconv.FormatInt(now.UnixMilli(), 10)
	for _, tier := range city.Tiers {
		rule, _ := s.params().Rule(cityCode, tier)
		demand, supply := map[string]float64{}, map[string]float64{}
		for _, c := range cc.cells {
			demand[c] = city.Demand(domain.CellWindow{Bookings: float64(w.Bookings[c][tier]),
				Riders: float64(w.Riders[c]), NoDriver: float64(w.NoDriver[c][tier])})
			var sum int
			for _, byTier := range w.Supply[c] {
				sum += byTier[tier]
			}
			supply[c] = float64(sum) / float64(len(sampled))
		}
		prev, err := s.Surges.SurgeMap(ctx, cityCode, tier)
		if err != nil {
			return SurgeResult{}, err
		}
		next := SurgeMap{Version: ver, At: now, Cells: map[string]int{}}
		var changed []*pricingv1.SurgeCell
		for _, c := range cc.cells {
			d := domain.Smooth(demand[c], pick(demand, cc.neighbours[c]))
			sp := domain.Smooth(supply[c], pick(supply, cc.neighbours[c]))
			p := max(prev.Cells[c], 10)
			x := domain.Step(p, city.Target(d/max(sp, 1)), rule.SurgeCapX10, emergency, city.EmergencyCapX10)
			if x > 10 {
				next.Cells[c] = x
				s.m.surgeCells.Record(ctx, float64(x)/10, cityTier(cityCode, tier))
			}
			if x != p {
				changed = append(changed, &pricingv1.SurgeCell{Cell: c, Multiplier: float64(x) / 10})
			}
		}
		if err := s.Surges.WriteSurge(ctx, cityCode, tier, next); err != nil {
			return SurgeResult{}, err
		}
		res.Surging[tier], res.Changed[tier] = len(next.Cells), len(changed)
		if err := s.Events.SurgeUpdated(ctx, &pricingv1.SurgeUpdated{City: cityCode, Tier: tier, Version: ver,
			Changed: changed, AtMs: now.UnixMilli()}); err != nil {
			// Quoting pods poll the version, so a lost event only delays the heat map.
			slog.WarnContext(ctx, "SurgeUpdated not produced", obs.City(cityCode), obs.Tier(tier), obs.Err(err))
		}
	}
	return res, nil
}

// pick returns the values of cells, 0 for cells outside the city.
func pick(v map[string]float64, cells []string) []float64 {
	out := make([]float64, len(cells))
	for i, c := range cells {
		out[i] = v[c]
	}
	return out
}
