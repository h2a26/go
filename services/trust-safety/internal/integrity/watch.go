// Package integrity is ts-integrity's per-driver state (trust-safety TSD §13.10): mock pings
// and impossible speed between a driver's consecutive points.
package integrity

import (
	"sync"
	"time"

	"github.com/h2a26/go/internal/geo"
	"github.com/h2a26/go/services/trust-safety/internal/domain"
)

// MockEvery is how often a driver's mock pings are reported while they keep coming.
const MockEvery = time.Minute

// Point is one location point of a driver's device.
type Point struct {
	Seq uint64
	P   geo.Point
	// AccM is the reported accuracy; a jump within both accuracies is not counted.
	AccM float64
	// At is the device's time: buffered points reach the gateway together.
	At   time.Time
	Mock bool
}

type state struct {
	last     *Point
	hits     []time.Time
	mockSent time.Time
}

// Watch keeps the drivers of the partitions this instance owns; it is safe for concurrent use.
type Watch struct {
	mu      sync.Mutex
	drivers map[string]*state
}

// New returns an empty watch.
func New() *Watch { return &Watch{drivers: map[string]*state{}} }

// Reset forgets every driver (a rebalance): a few pings' hits are lost, never doubled.
func (w *Watch) Reset() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.drivers = map[string]*state{}
}

// Signals are what one ping found; the caller reports them, then calls Done.
type Signals struct{ Mock, Speed bool }

// Ping adds a point; now is the wall clock that paces mock reports.
func (w *Watch) Ping(driverID string, p Point, r domain.RiskRules, now time.Time) Signals {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := w.drivers[driverID]
	if s == nil {
		s = &state{}
		w.drivers[driverID] = s
	}
	if p.Mock {
		return Signals{Mock: now.Sub(s.mockSent) >= MockEvery}
	}
	if s.last == nil || p.At.IsZero() || s.last.At.IsZero() {
		s.last = &p
		return Signals{}
	}
	if p.Seq <= s.last.Seq {
		return Signals{} // a redelivery or out of order
	}
	dt := p.At.Sub(s.last.At)
	if dt < time.Second {
		return Signals{}
	}
	d := geo.Distance(s.last.P, p.P) - s.last.AccM - p.AccM
	s.last = &p
	if d <= 0 || d/dt.Seconds()*3.6 <= r.SpeedMaxKmh {
		return Signals{}
	}
	kept := s.hits[:0]
	for _, h := range s.hits {
		if p.At.Sub(h) < r.SpeedWindow {
			kept = append(kept, h)
		}
	}
	s.hits = append(kept, p.At)
	return Signals{Speed: len(s.hits) >= r.SpeedHits}
}

// Done records that the signals were reported: mock pings are quiet for MockEvery, and the
// speed hits start again.
func (w *Watch) Done(driverID string, sig Signals, now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := w.drivers[driverID]
	if s == nil {
		return
	}
	if sig.Mock {
		s.mockSent = now
	}
	if sig.Speed {
		s.hits = nil
	}
}
