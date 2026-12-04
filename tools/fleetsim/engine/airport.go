package engine

import (
	"slices"
	"time"

	"github.com/h2a26/go/tools/internal/geo"
	"github.com/h2a26/go/tools/internal/poi"
)

// Airport queue (dispatch FSD DSP-FR-07, DSP-BR-09). Drivers waiting in the holding
// geofence form a FIFO queue; requests picked up in the airport zone are offered to
// the queue in order before anyone else. A driver outside the geofence for longer than
// DSP-P-09 loses their place; a driver whose airport trip was shorter than DSP-P-10
// comes back with a priority token and rejoins at the front.
//
// The simulator has one vehicle tier, so there is one queue per zone, not one per tier.

const (
	defaultExitTolerance = 5 * time.Minute // DSP-P-09
	defaultShortTripM    = 8000.0          // DSP-P-10
	stepOutMedian        = 4 * time.Minute // assumption: short trips to the toilet or food stalls
)

// airportQueue is the queue itself, kept free of simulator details so the rules can be
// tested on their own.
type airportQueue struct {
	tol   time.Duration
	order []int32 // head first
	ent   map[int32]*queueEntry
}

type queueEntry struct {
	joined   time.Time
	outSince time.Time // zero while inside the geofence
	priority bool
}

func newAirportQueue(tol time.Duration) *airportQueue {
	return &airportQueue{tol: tol, ent: map[int32]*queueEntry{}}
}

func (a *airportQueue) has(id int32) bool { return a.ent[id] != nil }

func (a *airportQueue) len() int { return len(a.order) }

// join appends a driver, or, with a priority token, places them behind any earlier
// priority drivers at the front.
func (a *airportQueue) join(id int32, now time.Time, priority bool) {
	if a.has(id) {
		return
	}
	at := len(a.order)
	if priority {
		at = 0
		for at < len(a.order) && a.ent[a.order[at]].priority {
			at++
		}
	}
	a.order = slices.Insert(a.order, at, id)
	a.ent[id] = &queueEntry{joined: now, priority: priority}
}

func (a *airportQueue) remove(id int32) *queueEntry {
	e := a.ent[id]
	if e == nil {
		return nil
	}
	delete(a.ent, id)
	if i := slices.Index(a.order, id); i >= 0 {
		a.order = slices.Delete(a.order, i, i+1)
	}
	return e
}

// observe applies the exit rule to one position report; it reports whether the driver
// lost their place.
func (a *airportQueue) observe(id int32, inside bool, now time.Time) bool {
	e := a.ent[id]
	if e == nil {
		return false
	}
	switch {
	case inside:
		e.outSince = time.Time{}
	case e.outSince.IsZero():
		e.outSince = now
	case now.Sub(e.outSince) > a.tol:
		a.remove(id)
		return true
	}
	return false
}

// skipped reports whether an eligible driver other than id stands ahead of id (or
// anywhere in the queue, when id is not queued).
func (a *airportQueue) skipped(id int32, eligible func(int32) bool) bool {
	for _, x := range a.order {
		if x == id {
			return false
		}
		if a.ent[x].outSince.IsZero() && eligible(x) {
			return true
		}
	}
	return false
}

// head returns the first driver in order that eligible accepts.
func (a *airportQueue) head(eligible func(int32) bool) (int32, bool) {
	for _, id := range a.order {
		if a.ent[id].outSince.IsZero() && eligible(id) {
			return id, true
		}
	}
	return -1, false
}

// airport binds a queue to one scenario event and the engine.
type airport struct {
	ev       Event
	q        *airportQueue
	shortM   float64
	holdNode int32
	seeded   bool
	inflow   float64
	away     map[int32]time.Time // driver → when they are back inside (simulated excursions)
	maxLen   int
	closed   bool
}

func newAirport(ev Event) *airport {
	tol := time.Duration(ev.ExitToleranceMin * float64(time.Minute))
	if tol <= 0 {
		tol = defaultExitTolerance
	}
	short := ev.ShortTripKm * 1000
	if short <= 0 {
		short = defaultShortTripM
	}
	return &airport{ev: ev, q: newAirportQueue(tol), shortM: short, holdNode: -1, away: map[int32]time.Time{}}
}

func (a *airport) inZone(p geo.Point) bool { return geo.Distance(p, a.ev.Centre) <= a.ev.RadiusM }

func (a *airport) inHold(p geo.Point) bool {
	return geo.Distance(p, a.ev.HoldCentre) <= a.ev.HoldRadiusM
}

func (a *airport) active(min float64) bool { return min >= a.ev.FromMin && min < a.ev.ToMin }

// airportTick seeds and feeds the holding area, simulates drivers stepping out, and
// applies the join and exit rules from each driver's position.
func (e *Engine) airportTick(min float64) {
	a := e.ap
	if a == nil {
		return
	}
	if a.holdNode < 0 {
		n, ok := e.G.Nearest(a.ev.HoldCentre, a.ev.HoldRadiusM)
		if !ok {
			e.M.Unplaceable++ // the holding area is off the graph: the queue cannot run
			e.ap = nil
			return
		}
		a.holdNode = n
	}
	if !a.active(min) {
		if a.seeded && !a.closed { // the queue closes: everyone goes back to the city
			a.closed = true
			for _, d := range e.drivers {
				a.q.remove(d.ID)
				d.queued, d.returning = false, false
			}
		}
		return
	}
	if !a.seeded {
		a.seeded = true
		e.spawnInHold(a.ev.Drivers)
	}
	a.inflow += a.ev.InflowPerMin / 60
	k := poisson(e.r, a.inflow)
	a.inflow = 0
	e.spawnInHold(k)

	for _, d := range e.drivers {
		if d.State != Available {
			continue
		}
		inside := a.inHold(d.Pos)
		if t, ok := a.away[d.ID]; ok {
			if e.now.Before(t) {
				inside = false
			} else {
				delete(a.away, d.ID)
			}
		}
		if d.queued {
			if inside && a.ev.StepOutPerHour > 0 && e.r.Float64() < a.ev.StepOutPerHour/3600 {
				a.away[d.ID] = e.now.Add(lognormal(e.r, stepOutMedian, 0.5))
				inside = false
			}
			if a.q.observe(d.ID, inside, e.now) {
				d.queued = false
				e.M.AirportLostPlace++
			}
			continue
		}
		if inside {
			a.q.join(d.ID, e.now, d.returning)
			if d.returning {
				e.M.AirportPriorityReentry++
			}
			d.queued, d.returning = true, false
			e.M.AirportJoined++
		}
	}
	a.maxLen = max(a.maxLen, a.q.len())
}

// spawnInHold brings n offline drivers online inside the holding area (drivers who
// drove there to wait).
func (e *Engine) spawnInHold(n int) {
	a := e.ap
	for ; n > 0 && len(e.offline) > 0; n-- {
		p := poi.InDisc(a.ev.HoldCentre, a.ev.HoldRadiusM*0.8, e.r)
		node, ok := e.G.Nearest(p, a.ev.HoldRadiusM)
		if !ok || !a.inHold(e.G.Nodes[node]) {
			node = a.holdNode
		}
		id := e.offline[len(e.offline)-1]
		e.offline = e.offline[:len(e.offline)-1]
		d := e.drivers[id]
		edge, _ := e.G.Wander(node, -1, e.r)
		d.at, d.to, d.prog, d.route = node, edge.To, 0, nil
		d.Pos, d.State, d.idleSince = e.G.Nodes[node], Available, e.now
		d.nextPing = e.now.Add(time.Duration(e.r.Int64N(int64(e.P.PingAvailable))))
		if e.plat != nil {
			e.online(d)
		}
	}
}

// airportCandidate returns the queue's first eligible driver for an airport request.
func (e *Engine) airportCandidate(q *Request) (cand, bool) {
	id, ok := e.ap.q.head(func(id int32) bool {
		d := e.drivers[id]
		return d.State == Available && !q.tried[id]
	})
	if !ok {
		return cand{}, false
	}
	d := e.drivers[id]
	eta := geo.Distance(d.Pos, q.Pickup) * e.P.RoadFactor / (e.P.RankSpeedMps * e.sf)
	return cand{id: id, rank: eta, etaS: eta}, true
}

// checkAirportOrder counts an airport offer that passed over an eligible queued driver
// (DSP-FR-07: the queue is offered in order). In external mode it checks the platform's
// dispatcher against the simulator's view of the queue, which only holds if both use the
// same geofences and DSP-P-09/P-10 values.
func (e *Engine) checkAirportOrder(q *Request, d *Driver) {
	if e.ap == nil || !q.airport {
		return
	}
	if e.ap.q.skipped(d.ID, func(id int32) bool {
		return id != d.ID && e.drivers[id].State == Available && !q.tried[id]
	}) {
		e.M.AirportOutOfOrder++
	}
}

// leaveQueue removes an assigned driver from the queue.
func (e *Engine) leaveQueue(d *Driver) {
	if !d.queued || e.ap == nil {
		return
	}
	d.queued = false
	if ent := e.ap.q.remove(d.ID); ent != nil {
		e.M.AirportQueueWait.Record(e.now.Sub(ent.joined))
	}
}

// airportTripDone grants the priority token after a short airport trip and sends the
// driver back to the holding area.
func (e *Engine) airportTripDone(d *Driver, q *Request) {
	if e.ap == nil || !q.airport || d.tripM >= e.ap.shortM {
		return
	}
	e.M.AirportShortTrips++
	d.returning = true
	e.routeTo(d, e.ap.holdNode)
}

// shortAirportDrop returns a drop-off within reach of the short-trip rule.
func (e *Engine) shortAirportDrop() geo.Point {
	return geo.Offset(e.ap.ev.Centre, 360*e.r.Float64(), 2000+2500*e.r.Float64())
}

func airportCounters(e *Engine, c map[string]int64) {
	if e.ap == nil {
		return
	}
	m := e.M
	c["airport_joined"] = m.AirportJoined
	c["airport_assigned_from_queue"] = m.AirportFromQueue
	c["airport_assigned_outside_queue"] = m.AirportOutsideQueue
	c["airport_offers_out_of_order"] = m.AirportOutOfOrder
	c["airport_lost_place"] = m.AirportLostPlace
	c["airport_short_trips"] = m.AirportShortTrips
	c["airport_priority_reentries"] = m.AirportPriorityReentry
	c["airport_queue_max"] = int64(e.ap.maxLen)
	c["airport_queue_at_end"] = int64(e.ap.q.len())
}
