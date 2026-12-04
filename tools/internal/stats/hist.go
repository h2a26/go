// Package stats has a small log-linear latency histogram (HDR-style) that is safe for
// concurrent use and cheap enough for tens of thousands of records per second.
package stats

import (
	"encoding/json"
	"math"
	"math/bits"
	"sync"
	"time"
)

// subBits sets precision: 2^subBits sub-buckets per power of two, so the relative
// error of a reported quantile is below 1/2^subBits (under 1% with 7).
const subBits = 7

const subCount = 1 << subBits

// Histogram records non-negative durations with microsecond resolution.
type Histogram struct {
	mu     sync.Mutex
	counts []uint64
	n      uint64
	sum    float64 // microseconds
	min    uint64
	max    uint64
}

// New returns an empty histogram.
func New() *Histogram { return &Histogram{min: math.MaxUint64} }

func index(v uint64) int {
	if v < subCount {
		return int(v)
	}
	e := bits.Len64(v) - 1 - subBits // shift so the top subBits+1 bits remain
	return (e+1)*subCount + int(v>>uint(e)) - subCount
}

func lowerBound(i int) uint64 {
	if i < subCount {
		return uint64(i)
	}
	e := i/subCount - 1
	m := uint64(i%subCount + subCount)
	return m << uint(e)
}

// Record adds one observation; negative durations count as zero.
func (h *Histogram) Record(d time.Duration) {
	us := d.Microseconds()
	if us < 0 {
		us = 0
	}
	v := uint64(us)
	i := index(v)
	h.mu.Lock()
	if i >= len(h.counts) {
		grown := make([]uint64, i+1)
		copy(grown, h.counts)
		h.counts = grown
	}
	h.counts[i]++
	h.n++
	h.sum += float64(v)
	if v < h.min {
		h.min = v
	}
	if v > h.max {
		h.max = v
	}
	h.mu.Unlock()
}

// Merge adds all observations of o into h.
func (h *Histogram) Merge(o *Histogram) {
	o.mu.Lock()
	counts := append([]uint64(nil), o.counts...)
	n, sum, mn, mx := o.n, o.sum, o.min, o.max
	o.mu.Unlock()
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(counts) > len(h.counts) {
		grown := make([]uint64, len(counts))
		copy(grown, h.counts)
		h.counts = grown
	}
	for i, c := range counts {
		h.counts[i] += c
	}
	h.n += n
	h.sum += sum
	if n > 0 {
		h.min = min(h.min, mn)
		h.max = max(h.max, mx)
	}
}

// Count returns the number of observations.
func (h *Histogram) Count() uint64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.n
}

// Quantile returns the value at quantile q in [0,1]. The answer is the upper edge of the
// bucket holding the q-th observation, capped at the observed maximum.
func (h *Histogram) Quantile(q float64) time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.quantileLocked(q)
}

func (h *Histogram) quantileLocked(q float64) time.Duration {
	if h.n == 0 {
		return 0
	}
	rank := uint64(math.Ceil(q * float64(h.n)))
	if rank < 1 {
		rank = 1
	}
	var seen uint64
	for i, c := range h.counts {
		seen += c
		if seen >= rank {
			upper := lowerBound(i+1) - 1
			if upper > h.max {
				upper = h.max
			}
			if upper < h.min {
				upper = h.min
			}
			return time.Duration(upper) * time.Microsecond
		}
	}
	return time.Duration(h.max) * time.Microsecond
}

// Summary is a JSON-friendly snapshot; durations are in milliseconds.
type Summary struct {
	Count  uint64  `json:"count"`
	MeanMs float64 `json:"mean_ms"`
	MinMs  float64 `json:"min_ms"`
	P50Ms  float64 `json:"p50_ms"`
	P90Ms  float64 `json:"p90_ms"`
	P95Ms  float64 `json:"p95_ms"`
	P99Ms  float64 `json:"p99_ms"`
	P999Ms float64 `json:"p999_ms"`
	MaxMs  float64 `json:"max_ms"`
}

func ms(d time.Duration) float64 { return math.Round(float64(d.Microseconds())) / 1000 }

// Summarize returns count, mean and common quantiles.
func (h *Histogram) Summarize() Summary {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.n == 0 {
		return Summary{}
	}
	return Summary{
		Count:  h.n,
		MeanMs: math.Round(h.sum/float64(h.n)) / 1000,
		MinMs:  float64(h.min) / 1000,
		P50Ms:  ms(h.quantileLocked(0.50)),
		P90Ms:  ms(h.quantileLocked(0.90)),
		P95Ms:  ms(h.quantileLocked(0.95)),
		P99Ms:  ms(h.quantileLocked(0.99)),
		P999Ms: ms(h.quantileLocked(0.999)),
		MaxMs:  float64(h.max) / 1000,
	}
}

// MarshalJSON writes the summary.
func (h *Histogram) MarshalJSON() ([]byte, error) { return json.Marshal(h.Summarize()) }
