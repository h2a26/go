package domain

import (
	"math"
	"time"
)

// CellWindow is one res-7 cell and tier over the surge window (TSD §5.4).
type CellWindow struct {
	Bookings float64 // TripRequested
	Riders   float64 // distinct riders who quoted
	NoDriver float64 // NoDriverFound
	Supply   float64 // mean available drivers in the sampler's minutes
}

// Demand weighs the window's demand signals (PRC-BR-06, PRC-P-13/14).
func (c City) Demand(w CellWindow) float64 {
	return w.Bookings + c.QuoteWeight*w.Riders + c.NoDriverWeight*w.NoDriver
}

// Smooth blends a cell's value with the mean of its 6 neighbours at weight 0.5, so one
// busy cell next to quiet ones surges less and a boundary does not jump.
func Smooth(v float64, neighbours []float64) float64 {
	if len(neighbours) == 0 {
		return v
	}
	var sum float64
	for _, n := range neighbours {
		sum += n
	}
	return (v + 0.5*sum/float64(len(neighbours))) / 1.5
}

// Target is the multiplier in tenths the surge curve gives for a demand/supply ratio,
// interpolated linearly and rounded to 0.1.
func (c City) Target(ratio float64) int {
	pts := c.Curve
	if len(pts) == 0 {
		return 10
	}
	if ratio <= pts[0].Ratio {
		return pts[0].X10
	}
	for i := 1; i < len(pts); i++ {
		a, b := pts[i-1], pts[i]
		if ratio <= b.Ratio {
			f := (ratio - a.Ratio) / (b.Ratio - a.Ratio)
			return int(math.Round(float64(a.X10) + f*float64(b.X10-a.X10)))
		}
	}
	return pts[len(pts)-1].X10
}

// MaxStepX10 is the largest change per interval (±0.2, PRC-BR-06).
const MaxStepX10 = 2

// Step moves a cell from its previous multiplier toward target: at most ±0.2, floor 1.0,
// at most the tier cap; with the city's emergency cap on, at most that cap at once, with
// no smoothing on the way down (PRC-BR-08).
func Step(prev, target, capX10 int, emergency bool, emergencyCapX10 int) int {
	prev = max(prev, 10)
	next := min(max(target, prev-MaxStepX10), prev+MaxStepX10)
	next = min(max(next, 10), capX10)
	if emergency {
		next = min(next, emergencyCapX10)
	}
	return max(next, 10)
}

// DecayAfter is how long a surge map may go without an update before quoting starts
// decaying it toward 1.0 by 0.2 a minute (TSD §5.4: the surge leader is gone).
const DecayAfter = 5 * time.Minute

// Decay returns a multiplier as quoting should use it when the map is age old.
func Decay(x10 int, age time.Duration) int {
	if age <= DecayAfter {
		return x10
	}
	return max(10, x10-MaxStepX10*int((age-DecayAfter)/time.Minute))
}
