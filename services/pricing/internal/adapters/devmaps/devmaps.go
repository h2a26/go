// Package devmaps stands in for the maps service on a laptop (ADR-0015) until maps is
// built: straight-line distance times a detour factor at a city speed, one service area
// and one airport zone per city, and dispatch regions by H3 res-5 cell. Pricing refuses
// it outside ENV=local.
package devmaps

import (
	"context"
	"hash/fnv"
	"math"

	"github.com/h2a26/go/services/pricing/internal/app"
	"github.com/h2a26/go/services/pricing/internal/geo"
)

// Area is a circular service area or zone.
type Area struct {
	ID      string
	Centre  geo.Point
	RadiusM float64
}

// City is one city's stand-in geography.
type City struct {
	Code  string
	Area  Area
	Zones []Area // surcharge zones
}

// KUL is Klang Valley: 55 km around central Kuala Lumpur, with KLIA as the airport zone.
var KUL = City{Code: "KUL",
	Area:  Area{ID: "KUL", Centre: geo.FromDeg(3.1390, 101.6869), RadiusM: 55000},
	Zones: []Area{{ID: "KUL-KLIA", Centre: geo.FromDeg(2.7456, 101.7072), RadiusM: 4000}}}

// Maps implements app.Maps.
type Maps struct {
	Cities []City
	// Regions spreads pickups over dispatch regions 0..Regions-1, which must not exceed
	// the partitions of dispatch.job.requested.v1 (6 locally).
	Regions int
	// Confidence is the ETA confidence every route reports; below PRC-P-15 (0.6) every
	// quote is a range.
	Confidence float64
}

const (
	detour      = 1.35 // road distance over straight-line distance
	speedMps    = 25 / 3.6
	matrixMps   = 22 / 3.6 // drivers come through side streets
	p90Factor   = 1.4
	matrixFixed = 60 // seconds to pull out and turn
)

var _ app.Maps = Maps{}

// LookupZones implements app.Maps.
func (m Maps) LookupZones(_ context.Context, pickup, dropoff geo.Point) (app.Zones, error) {
	for _, c := range m.Cities {
		if geo.DistanceM(c.Area.Centre, pickup) > c.Area.RadiusM || geo.DistanceM(c.Area.Centre, dropoff) > c.Area.RadiusM {
			continue
		}
		z := app.Zones{City: c.Code, InServiceArea: true, RegionID: m.region(pickup)}
		for _, a := range c.Zones {
			from := geo.DistanceM(a.Centre, pickup) <= a.RadiusM
			if from {
				z.PickupZoneIDs = append(z.PickupZoneIDs, a.ID)
			}
			if from || geo.DistanceM(a.Centre, dropoff) <= a.RadiusM {
				z.ZoneIDs = append(z.ZoneIDs, a.ID)
			}
		}
		return z, nil
	}
	return app.Zones{}, nil
}

func (m Maps) region(p geo.Point) int32 {
	h := fnv.New32a()
	h.Write([]byte(geo.Cell(p, 5)))
	return int32(h.Sum32() % uint32(max(m.Regions, 1)))
}

// Route implements app.Maps.
func (m Maps) Route(_ context.Context, from, to geo.Point) (app.Route, error) {
	d := geo.DistanceM(from, to) * detour
	dur := int(math.Round(d/speedMps)) + matrixFixed
	return app.Route{DistanceM: int(math.Round(d)), DurationS: dur, DurationP90S: int(math.Round(float64(dur) * p90Factor)),
		Confidence: m.Confidence, TileVersion: "dev", SpeedVersion: "dev", ETAModelVersion: "dev"}, nil
}

// Matrix implements app.Maps.
func (m Maps) Matrix(_ context.Context, from []geo.Point, to geo.Point) ([]int, error) {
	out := make([]int, len(from))
	for i, f := range from {
		out[i] = int(math.Round(geo.DistanceM(f, to)*detour/matrixMps)) + matrixFixed
	}
	return out, nil
}

// CityCells implements app.Maps.
func (m Maps) CityCells(_ context.Context, city string) ([]string, error) {
	for _, c := range m.Cities {
		if c.Code == city {
			return geo.Disk(c.Area.Centre, c.Area.RadiusM, geo.ResSurge)
		}
	}
	return nil, nil
}
