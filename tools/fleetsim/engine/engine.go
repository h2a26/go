// Package engine is the KL fleet simulator's core: drivers moving on a road graph,
// riders requesting trips from a demand model, and an in-process reference dispatcher
// (sequential offers, as in ADR-0009) so dispatch parameters can be explored before the
// dispatch prototype exists. It runs in simulated time (1 s ticks), as fast as the CPU
// allows or paced to the wall clock when its pings feed real services.
package engine

import (
	"context"
	"math"
	"math/rand/v2"
	"time"

	"github.com/h2a26/go/tools/fleetsim/demand"
	"github.com/h2a26/go/tools/fleetsim/roadgraph"
	"github.com/h2a26/go/tools/internal/geo"
	"github.com/h2a26/go/tools/internal/poi"
)

// State is a driver's operational state.
type State uint8

// Driver states.
const (
	Offline State = iota
	Available
	Offered
	ToPickup
	OnTrip
)

func (s State) String() string {
	return [...]string{"OFFLINE", "AVAILABLE", "OFFERED", "TO_PICKUP", "ON_TRIP"}[s]
}

// Driver is one simulated driver.
type Driver struct {
	ID      int32
	State   State
	Pos     geo.Point
	Heading float64

	at, to     int32
	prog       float64
	route      []int32
	trip       int32
	idleSince  time.Time
	dwellUntil time.Time
	nextPing   time.Time
	pingSeq    uint64
	bias       float64 // per-driver acceptance multiplier
	tripM      float64 // distance driven on the current trip
	queued     bool    // waiting in the airport queue (parked)
	returning  bool    // heading back to the airport with a priority token
	offer      string  // external mode: offer being shown
	startDue   bool    // external mode: StartTrip once boarding ends
}

type reqState uint8

const (
	searching reqState = iota
	assigned
	onBoard
	done
	cancelled
)

// Request is one rider's trip request.
type Request struct {
	ID       int32
	Created  time.Time
	Pickup   geo.Point
	Drop     geo.Point
	Burst    bool
	airport  bool // picked up in the airport zone
	pNode    int32
	dNode    int32
	state    reqState
	patience time.Duration

	firstOffer, assignedAt, pickedUp time.Time
	offers                           int
	tried                            map[int32]bool
	driver                           int32
	nextSearch                       time.Time
	pending                          *offer
	driverCancelAt                   time.Time
	searchFrom                       time.Time // patience runs from here: creation, or the driver's cancel
	tripID                           string    // external mode
	wallCreated                      time.Time // external mode: when the booking call was made
}

type offer struct {
	req, driver int32
	sent        time.Time
	decideAt    time.Time
	accept      bool
	estPickupS  float64
}

// Engine is one simulation.
type Engine struct {
	G  *roadgraph.Graph
	Sc *Scenario
	P  Params

	Sink Sink
	Rec  *Recorder
	M    *Metrics
	// Speed paces realtime runs at Speed simulated seconds per wall second (default 1).
	// Only for dry runs against the fake platform, whose timers are scaled to match.
	Speed float64

	rt   *roadgraph.Router
	r    *rand.Rand
	dm   *demand.Model
	ap   *airport
	hour int

	plat      Platform // external mode when set
	trips     map[string]int32
	extOffers map[string]*extOffer
	wallStart time.Time
	runID     uint64
	start     time.Time
	now       time.Time
	drivers   []*Driver
	offline   []int32
	reqs      []*Request
	open      []int32
	offers    []*offer
	grid      map[[2]int32][]int32
	busy      map[int32]int32 // driver → request it is assigned to (the L2 check)
	debt      float64
	burstDbt  map[int]float64
	early     map[string]time.Time // external mode: offers seen before their CreateTrip returned
	sf        float64
	peak      int
	tripsDay  float64
}

// New builds an engine; dm places trip ends and drivers coming online.
func New(g *roadgraph.Graph, sc *Scenario, p Params, dm *demand.Model, startDay time.Time, seed uint64) (*Engine, error) {
	if err := sc.validate(); err != nil {
		return nil, err
	}
	st := stages[sc.Stage]
	myt := time.FixedZone("MYT", 8*3600)
	day := time.Date(startDay.Year(), startDay.Month(), startDay.Day(), 0, 0, 0, 0, myt)
	e := &Engine{
		G: g, Sc: sc, P: p, M: NewMetrics(), Sink: nopSink{}, dm: dm,
		rt: g.NewRouter(), r: rand.New(rand.NewPCG(seed, 0x5eed)),
		start: day.Add(time.Duration(sc.StartHour * float64(time.Hour))), grid: map[[2]int32][]int32{},
		busy: map[int32]int32{}, burstDbt: map[int]float64{},
		peak: int(float64(st.PeakDrivers) * sc.SupplyScale), tripsDay: st.TripsPerDay * sc.DemandScale,
	}
	e.now = e.start
	e.hour = int(sc.StartHour)
	for _, ev := range sc.Events {
		if ev.Kind == "airport_queue" {
			e.ap = newAirport(ev)
		}
	}
	for i := range e.peak {
		e.drivers = append(e.drivers, &Driver{ID: int32(i), trip: -1, bias: 0.85 + 0.3*e.r.Float64()})
		e.offline = append(e.offline, int32(i))
	}
	return e, nil
}

// Now is the simulated time.
func (e *Engine) Now() time.Time { return e.now }

// Drivers exposes drivers (read-only use).
func (e *Engine) Drivers() []*Driver { return e.drivers }

func (e *Engine) minute() float64 { return e.now.Sub(e.start).Minutes() }

// randomPoint returns a pickup-weighted point for this hour (also where drivers log on).
func (e *Engine) randomPoint() geo.Point { return e.dm.Origin(e.hour, e.r) }

func (e *Engine) placeOnGraph(p geo.Point) (int32, bool) { return e.G.Nearest(p, 1500) }

// Run advances the simulation to the end of the scenario. With realtime set, each
// simulated second waits for a wall-clock second.
func (e *Engine) Run(ctx context.Context, realtime bool) error {
	end := e.start.Add(time.Duration(e.Sc.Minutes * float64(time.Minute)))
	wall := time.Now()
	e.wallStart, e.runID = wall, uint64(wall.UnixNano())
	if e.plat != nil {
		realtime = true // the platform runs on the wall clock
	}
	for i := 0; e.now.Before(end); i++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if realtime {
			if d := time.Until(wall.Add(time.Duration(float64(i) * float64(time.Second) / e.speed()))); d > 0 {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(d):
				}
			} else if d < -2*time.Second {
				e.M.Lag.Store(int64(-d / time.Millisecond))
			}
		}
		if err := e.Tick(); err != nil {
			return err
		}
	}
	e.M.finish(e)
	return nil
}

func (e *Engine) speed() float64 {
	if e.Speed > 0 {
		return e.Speed
	}
	return 1
}

// Tick advances one simulated second.
func (e *Engine) Tick() error {
	min := e.minute()
	hour := int(e.Sc.StartHour*60+min) / 60 % 24
	e.hour = hour
	e.sf = speedFactor(hour)
	for _, ev := range e.Sc.active("speed", min) {
		e.sf *= ev.Mult
	}
	e.supply(min, hour)
	e.demand(min, hour)
	e.airportTick(min)
	if e.plat != nil {
		e.extTick()
	} else {
		e.buildGrid()
		e.dispatch()
		e.resolveOffers()
	}
	e.cancellations()
	if err := e.move(); err != nil {
		return err
	}
	if e.Rec != nil {
		if err := e.Rec.snapshot(e); err != nil {
			return err
		}
	}
	e.now = e.now.Add(time.Second)
	return nil
}

func (e *Engine) supply(min float64, hour int) {
	target := float64(e.peak) * math.Min(1, math.Max(0.25, weekdayShare[hour]/9))
	for _, ev := range e.Sc.active("supply_drop", min) {
		target *= 1 - ev.Share
	}
	online := len(e.drivers) - len(e.offline)
	rampUp := 50.0 // drivers coming online per second at most
	for _, ev := range e.Sc.active("supply_return", min) {
		rampUp = ev.Mult
	}
	switch {
	case float64(online) < target:
		n := int(math.Min(target-float64(online), math.Max(1, rampUp)))
		if rampUp < 1 && e.r.Float64() > rampUp {
			n = 0
		}
		for ; n > 0 && len(e.offline) > 0; n-- {
			i := e.r.IntN(len(e.offline))
			id := e.offline[i]
			e.offline[i] = e.offline[len(e.offline)-1]
			e.offline = e.offline[:len(e.offline)-1]
			e.goOnline(e.drivers[id])
		}
	case float64(online) > target+1:
		// Take available drivers offline; drivers on a trip finish it first. A supply
		// drop event (rain, iftar) removes drivers faster than shift ends do.
		n := int(math.Min(float64(online)-target, 50))
		for _, d := range e.drivers {
			if n == 0 {
				break
			}
			if d.State == Available && !d.queued && !d.returning && e.r.Float64() < 0.2 {
				d.State = Offline
				if e.plat != nil {
					e.offlineHook(d)
				}
				e.offline = append(e.offline, d.ID)
				n--
			}
		}
	}
}

func (e *Engine) goOnline(d *Driver) {
	for range 10 {
		n, ok := e.placeOnGraph(e.randomPoint())
		if !ok || len(e.G.Adj[n]) == 0 {
			continue
		}
		edge, _ := e.G.Wander(n, -1, e.r)
		d.at, d.to, d.prog, d.route = n, edge.To, 0, nil
		d.Pos = e.G.Nodes[n]
		d.State = Available
		d.idleSince = e.now
		d.nextPing = e.now.Add(time.Duration(e.r.Int64N(int64(e.P.PingAvailable))))
		if e.plat != nil {
			e.online(d)
		}
		return
	}
	e.offline = append(e.offline, d.ID) // nowhere to put it; try again later
}

func (e *Engine) demand(min float64, hour int) {
	rate := e.tripsDay * weekdayShare[hour] / 100 / 3600
	for _, ev := range e.Sc.active("demand", min) {
		rate *= ev.Mult
	}
	e.debt += rate
	n := poisson(e.r, e.debt)
	e.debt = 0 // the Poisson draw already carries the rate; keep no fractional debt
	for range n {
		e.newRequest(e.randomPoint(), false)
	}
	for i, ev := range e.Sc.Events {
		if ev.Kind != "burst" || min < ev.FromMin || min >= ev.ToMin {
			continue
		}
		e.burstDbt[i] += float64(ev.Count) / ((ev.ToMin - ev.FromMin) * 60)
		k := poisson(e.r, e.burstDbt[i])
		e.burstDbt[i] = 0
		for range k {
			e.newRequest(poi.InDisc(ev.Centre, ev.RadiusM, e.r), true)
		}
	}
}

func poisson(r *rand.Rand, lambda float64) int {
	if lambda <= 0 {
		return 0
	}
	if lambda > 30 { // normal approximation
		return max(0, int(math.Round(lambda+math.Sqrt(lambda)*r.NormFloat64())))
	}
	l, k, p := math.Exp(-lambda), 0, 1.0
	for {
		p *= r.Float64()
		if p <= l {
			return k
		}
		k++
	}
}

func (e *Engine) newRequest(pickup geo.Point, burst bool) {
	pn, ok1 := e.placeOnGraph(pickup)
	atAirport := e.ap != nil && e.ap.active(e.minute()) && e.ap.inZone(pickup)
	drop := e.dm.Destination(e.hour, e.r)
	for range 5 {
		if geo.Distance(pickup, drop) > 1500 {
			break
		}
		drop = e.dm.Destination(e.hour, e.r)
	}
	if atAirport && e.r.Float64() < e.ap.ev.ShortTripShare {
		drop = e.shortAirportDrop()
	}
	dn, ok2 := e.placeOnGraph(drop)
	if !ok1 || !ok2 || pn == dn {
		e.M.Unplaceable++
		return
	}
	q := &Request{
		ID: int32(len(e.reqs)), Created: e.now, searchFrom: e.now, Pickup: e.G.Nodes[pn], Drop: e.G.Nodes[dn], Burst: burst, airport: atAirport,
		pNode: pn, dNode: dn, patience: lognormal(e.r, e.P.PatienceMedian, 0.5), tried: map[int32]bool{}, driver: -1,
	}
	e.reqs = append(e.reqs, q)
	e.open = append(e.open, q.ID)
	e.M.Requests++
	if e.Rec != nil {
		e.Rec.request(q)
	}
	if e.plat != nil {
		e.book(q)
	}
}

func lognormal(r *rand.Rand, median time.Duration, sigma float64) time.Duration {
	return time.Duration(float64(median) * math.Exp(sigma*r.NormFloat64()))
}

const cellM = 500.0

func (e *Engine) cell(p geo.Point) [2]int32 {
	d := cellM / 111320
	return [2]int32{int32(math.Floor(p.Lat / d)), int32(math.Floor(p.Lng / d))}
}

func (e *Engine) buildGrid() {
	clear(e.grid)
	for _, d := range e.drivers {
		if d.State == Available && !d.queued && !d.returning { // queued drivers only get airport jobs
			k := e.cell(d.Pos)
			e.grid[k] = append(e.grid[k], d.ID)
		}
	}
}

type cand struct {
	id   int32
	rank float64
	etaS float64
}

// candidates ranks available drivers near p by estimated pickup time minus an idle bonus.
func (e *Engine) candidates(q *Request, radiusM float64) []cand {
	k := e.cell(q.Pickup)
	rings := int32(math.Ceil(radiusM / cellM))
	var out []cand
	for di := -rings; di <= rings; di++ {
		for dj := -rings; dj <= rings; dj++ {
			for _, id := range e.grid[[2]int32{k[0] + di, k[1] + dj}] {
				d := e.drivers[id]
				if d.State != Available || q.tried[id] {
					continue
				}
				dist := geo.Distance(d.Pos, q.Pickup)
				if dist > radiusM {
					continue
				}
				eta := dist * e.P.RoadFactor / (e.P.RankSpeedMps * e.sf)
				if e.P.MaxPickupETA > 0 && eta > e.P.MaxPickupETA.Seconds() {
					continue
				}
				bonus := math.Min(e.P.IdleBonusCapS, e.now.Sub(d.idleSince).Minutes()*e.P.IdleBonusPerMin)
				out = append(out, cand{id, eta - bonus, eta})
			}
		}
	}
	// Partial selection of the best Candidates.
	n := min(len(out), e.P.Candidates)
	for i := range n {
		best := i
		for j := i + 1; j < len(out); j++ {
			if out[j].rank < out[best].rank {
				best = j
			}
		}
		out[i], out[best] = out[best], out[i]
	}
	return out[:n]
}

func (e *Engine) dispatch() {
	keep := e.open[:0]
	for _, id := range e.open {
		q := e.reqs[id]
		if q.state != searching {
			continue
		}
		keep = append(keep, id)
		if q.pending != nil || e.now.Before(q.nextSearch) {
			continue
		}
		var cs []cand
		if q.airport && e.ap != nil {
			if c, ok := e.airportCandidate(q); ok {
				cs = []cand{c} // the queue goes first, in order (DSP-FR-07)
			}
		}
		if len(cs) == 0 {
			cs = e.candidates(q, e.P.SearchRadiusM)
		}
		if len(cs) == 0 {
			cs = e.candidates(q, e.P.MaxRadiusM)
		}
		if len(cs) == 0 {
			e.M.NoCandidate++
			q.nextSearch = e.now.Add(e.P.RetryEvery)
			continue
		}
		c := cs[0]
		d := e.drivers[c.id]
		if d.State != Available { // the L1 compare-and-set
			e.M.L1Rejected++
			continue
		}
		e.checkAirportOrder(q, d)
		d.State = Offered
		o := &offer{req: q.ID, driver: d.ID, sent: e.now, estPickupS: c.etaS}
		if e.r.Float64() < e.P.MissRate {
			o.decideAt = e.now.Add(e.P.OfferTimeout)
			e.M.OffersMissed++
		} else {
			o.decideAt = e.now.Add(min(e.P.OfferTimeout, lognormal(e.r, e.P.ResponseMedian, 0.6)))
			p := (e.P.AcceptBase - e.P.AcceptPerMin*math.Max(0, c.etaS/60-3)) * d.bias
			o.accept = e.r.Float64() < math.Max(0.05, math.Min(0.98, p))
		}
		q.pending = o
		q.offers++
		q.tried[d.ID] = true
		if q.firstOffer.IsZero() {
			q.firstOffer = e.now
			e.M.TimeToFirstOffer.Record(e.now.Sub(q.Created))
		}
		e.offers = append(e.offers, o)
		e.M.OffersSent++
	}
	e.open = keep
}

func (e *Engine) resolveOffers() {
	keep := e.offers[:0]
	for _, o := range e.offers {
		if e.now.Before(o.decideAt) {
			keep = append(keep, o)
			continue
		}
		q, d := e.reqs[o.req], e.drivers[o.driver]
		q.pending = nil
		if q.state != searching || !o.accept {
			if d.State == Offered {
				d.State = Available
			}
			continue
		}
		// The L2 check: the trip service's transaction and unique constraint allow one
		// active assignment per driver and one driver per request.
		if other, ok := e.busy[d.ID]; ok {
			e.M.DoubleAssignments++
			_ = other
			continue
		}
		e.assign(q, d, o.estPickupS)
	}
	e.offers = keep
}

// assign records an accepted offer and sends the driver to the pickup.
func (e *Engine) assign(q *Request, d *Driver, estPickupS float64) {
	e.busy[d.ID] = q.ID
	e.M.OffersAccepted++
	if q.airport {
		if d.queued {
			e.M.AirportFromQueue++
		} else {
			e.M.AirportOutsideQueue++
		}
	}
	e.leaveQueue(d)
	// A driver returning to the airport with a priority token who takes another job
	// (the platform may offer one in external mode) gives the token up.
	d.returning = false
	q.state, q.driver, q.assignedAt = assigned, d.ID, e.now
	e.M.TimeToAssign.Record(e.now.Sub(q.Created))
	e.M.EstPickup.Record(time.Duration(estPickupS * float64(time.Second)))
	if e.Rec != nil {
		e.Rec.assign(e.now, q, d, estPickupS)
	}
	if e.r.Float64() < e.P.CancelAfterAccept {
		q.driverCancelAt = e.now.Add(time.Duration(30+e.r.IntN(90)) * time.Second)
	}
	d.State, d.trip = ToPickup, q.ID
	e.routeTo(d, q.pNode)
}

func (e *Engine) routeTo(d *Driver, target int32) {
	path, _, ok := e.rt.Path(d.to, target, e.sf)
	if !ok {
		path = []int32{d.to, target} // unreachable on the graph: drive straight (rare, counted)
		e.M.Unroutable++
	}
	d.route = path[1:]
}

func (e *Engine) cancellations() {
	for _, id := range e.open {
		q := e.reqs[id]
		if q.state == searching && e.now.Sub(q.searchFrom) > q.patience {
			q.state = cancelled
			e.M.CancelledSearching++
			if e.plat != nil && q.tripID != "" {
				e.plat.Cancel(q.tripID, "RIDER", "PATIENCE")
			}
			if q.pending != nil {
				q.pending.accept = false // withdraw; the driver is freed when the offer resolves
				q.pending.decideAt = e.now
			}
		}
	}
	for _, d := range e.drivers {
		if d.State != ToPickup {
			continue
		}
		q := e.reqs[d.trip]
		if !q.driverCancelAt.IsZero() && !e.now.Before(q.driverCancelAt) {
			e.M.CancelledByDriver++
			delete(e.busy, d.ID)
			d.State, d.trip, d.route, d.idleSince = Available, -1, nil, e.now
			q.state, q.driver, q.driverCancelAt = searching, -1, time.Time{}
			q.nextSearch, q.searchFrom = e.now, e.now // the rider waits again from now
			e.open = append(e.open, q.ID)
			if e.plat != nil {
				// Trip re-dispatches the job itself (trip TSD, driver cancellation).
				e.plat.Cancel(q.tripID, "DRIVER", "CHANGED_MIND")
			}
		}
	}
	if e.plat != nil { // no dispatch pass compacts the open list in external mode
		keep := e.open[:0]
		for _, id := range e.open {
			if e.reqs[id].state == searching {
				keep = append(keep, id)
			}
		}
		e.open = keep
	}
}

func (e *Engine) move() error {
	for _, d := range e.drivers {
		if d.State == Offline {
			continue
		}
		// Parked drivers still ping: boarding, waiting in the airport queue, or back at
		// the holding area with a priority token.
		parked := e.now.Before(d.dwellUntil) || d.queued || (d.returning && len(d.route) == 0 && d.at == d.to)
		if d.startDue && !parked {
			d.startDue = false
			e.plat.StartTrip(e.reqs[d.trip].tripID, DriverID(d.ID))
		}
		budget := e.sf // seconds of driving this tick, scaled by traffic
		if parked {
			budget = 0
		}
		for budget > 0 {
			edge, ok := e.G.EdgeBetween(d.at, d.to)
			if !ok { // teleported by a straight-line fallback route
				edge = roadgraph.Edge{To: d.to, LenM: float32(geo.Distance(e.G.Nodes[d.at], e.G.Nodes[d.to])), SpeedMps: 8}
			}
			v := float64(edge.SpeedMps)
			remain := float64(edge.LenM) - d.prog
			if v*budget < remain {
				d.prog += v * budget
				if d.State == OnTrip {
					d.tripM += v * budget
				}
				break
			}
			budget -= remain / v
			if d.State == OnTrip {
				d.tripM += remain
			}
			d.at, d.prog = d.to, 0
			if len(d.route) > 0 {
				d.to, d.route = d.route[0], d.route[1:]
				continue
			}
			if d.State == ToPickup || d.State == OnTrip {
				e.arrive(d)
				break
			}
			if d.returning {
				break // waits at the holding area; airportTick queues it
			}
			next, ok := e.G.Wander(d.at, -1, e.r)
			if !ok {
				break
			}
			d.to = next.To
		}
		a, b := e.G.Nodes[d.at], e.G.Nodes[d.to]
		if l := geo.Distance(a, b); l > 0 {
			d.Pos = geo.Lerp(a, b, d.prog/l)
			d.Heading = geo.Bearing(a, b)
		}
		if !e.now.Before(d.nextPing) {
			iv := e.P.PingAvailable
			if d.State == ToPickup || d.State == OnTrip {
				iv = e.P.PingOnTrip
			}
			d.nextPing = e.now.Add(iv)
			d.pingSeq++
			e.M.Pings++
			if err := e.Sink.Ping(Ping{DriverID: DriverID(d.ID), Seq: d.pingSeq, Pos: jitter(e.r, d.Pos, e.P.GPSNoiseM),
				Heading: d.Heading, SpeedMps: float64(e.edgeSpeed(d)) * e.sf, At: e.now, State: d.State}); err != nil {
				return err
			}
		}
	}
	return nil
}

func (e *Engine) edgeSpeed(d *Driver) float32 {
	if edge, ok := e.G.EdgeBetween(d.at, d.to); ok {
		return edge.SpeedMps
	}
	return 0
}

func jitter(r *rand.Rand, p geo.Point, sigma float64) geo.Point {
	if sigma <= 0 {
		return p
	}
	dx, dy := r.NormFloat64()*sigma, r.NormFloat64()*sigma
	return geo.Offset(p, math.Mod(math.Atan2(dx, dy)*180/math.Pi+360, 360), math.Hypot(dx, dy))
}

func (e *Engine) arrive(d *Driver) {
	q := e.reqs[d.trip]
	switch d.State {
	case ToPickup:
		q.state, q.pickedUp = onBoard, e.now
		e.M.PickupWait.Record(e.now.Sub(q.assignedAt))
		d.State, d.tripM = OnTrip, 0
		d.dwellUntil = e.now.Add(e.P.BoardingDwell)
		if e.plat != nil {
			e.plat.Arrived(q.tripID, DriverID(d.ID))
			d.startDue = true
		}
		e.routeTo(d, q.dNode)
	case OnTrip:
		q.state = done
		e.M.Completed++
		delete(e.busy, d.ID)
		d.State, d.trip, d.idleSince = Available, -1, e.now
		if e.plat != nil {
			e.plat.Complete(q.tripID, DriverID(d.ID), d.pingSeq, d.Pos)
		}
		e.airportTripDone(d, q)
	}
	if len(e.G.Adj[d.at]) > 0 && len(d.route) == 0 && d.State == Available {
		next, _ := e.G.Wander(d.at, -1, e.r)
		d.to = next.To
	}
}
