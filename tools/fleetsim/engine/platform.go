package engine

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/h2a26/go/tools/internal/geo"
)

// External mode: the platform prototypes (pricing, trip, dispatch) decide; the
// simulator plays riders and drivers. Riders book through pricing and trip; drivers
// receive offers from an event source (device.outbound.v1 or the device protocol),
// answer through dispatch and report pickups and drop-offs to trip. The in-process
// dispatcher is off. Calls never block the tick: the platform runs them in the
// background and reports results as events, which the engine applies at the next tick.

// Platform is the service stack under test, as the simulator drives it.
type Platform interface {
	Book(b Booking)
	Accept(offerID, driverID, requestID string)
	Decline(offerID, driverID, reason string)
	Arrived(tripID, driverID string)
	StartTrip(tripID, driverID string)
	Complete(tripID, driverID string, finalSeq uint64, at geo.Point)
	Cancel(tripID, actor, reason string)
	Events() <-chan PlatformEvent
}

// Presence is implemented by platforms whose event source needs to know who is online
// (the device protocol holds one stream per online driver).
type Presence interface {
	Online(driverID string)
	Offline(driverID string)
}

// Booking is one rider request.
type Booking struct {
	Req       int32
	RequestID string // idempotency key for CreateTrip
	RiderID   string
	Pickup    geo.Point
	Drop      geo.Point
}

// PlatformEventKind says what happened.
type PlatformEventKind uint8

// Event kinds.
const (
	EvBooked         PlatformEventKind = iota + 1 // CreateTrip returned
	EvBookFailed                                  // quote or CreateTrip failed
	EvOfferCreated                                // offer delivered to a driver
	EvOfferWithdrawn                              // the server took an offer back
	EvAccepted                                    // AcceptOffer returned OK
	EvAcceptRejected                              // AcceptOffer refused (expired, taken)
	EvTripUpdated                                 // TripUpdated frame
)

// PlatformEvent is one asynchronous result or pushed message.
type PlatformEvent struct {
	Kind     PlatformEventKind
	Req      int32 // EvBooked, EvBookFailed
	TripID   string
	OfferID  string
	DriverID string
	State    string // EvTripUpdated
	Pickup   geo.Point
	EtaS     float64
	HardCap  time.Time // wall clock
	At       time.Time // wall clock when the simulator received it
	Err      error
}

// DriverID is the external identity of simulated driver i.
func DriverID(i int32) string { return fmt.Sprintf("drv-%07d", i) }

func driverIndex(id string) (int32, bool) {
	s, ok := strings.CutPrefix(id, "drv-")
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseInt(s, 10, 32)
	return int32(n), err == nil
}

type extOffer struct {
	id, trip string
	driver   int32
	decideAt time.Time // sim time
	expires  time.Time // sim time
	accept   bool
	missed   bool
	answered bool
	etaS     float64
}

// UsePlatform switches the engine to external mode. It must be called before Run,
// which then always paces to the wall clock.
func (e *Engine) UsePlatform(p Platform) {
	e.plat = p
	e.trips = map[string]int32{}
	e.extOffers = map[string]*extOffer{}
	e.early = map[string]time.Time{}
}

// External reports whether a platform is in use.
func (e *Engine) External() bool { return e.plat != nil }

func (e *Engine) simTime(wall time.Time) time.Time {
	return e.start.Add(time.Duration(float64(wall.Sub(e.wallStart)) * e.speed()))
}

func (e *Engine) online(d *Driver) {
	if p, ok := e.plat.(Presence); ok {
		p.Online(DriverID(d.ID))
	}
}

func (e *Engine) offlineHook(d *Driver) {
	if p, ok := e.plat.(Presence); ok {
		p.Offline(DriverID(d.ID))
	}
}

func (e *Engine) book(q *Request) {
	q.wallCreated = time.Now()
	e.plat.Book(Booking{Req: q.ID, RequestID: fmt.Sprintf("req-%x-%d", e.runID, q.ID), RiderID: fmt.Sprintf("rdr-%07d", q.ID),
		Pickup: q.Pickup, Drop: q.Drop})
}

// extTick applies platform events and sends driver answers that are due.
func (e *Engine) extTick() {
	ch := e.plat.Events()
	for n := len(ch); n > 0; n-- {
		e.applyEvent(<-ch)
	}
	for id, o := range e.extOffers {
		d := e.drivers[o.driver]
		switch {
		case !o.answered && !o.missed && !e.now.Before(o.decideAt):
			o.answered = true
			if o.accept {
				e.plat.Accept(o.id, DriverID(d.ID), "acc-"+o.id)
			} else {
				e.plat.Decline(o.id, DriverID(d.ID), "NOT_INTERESTED")
				e.releaseOffer(id, o)
			}
		case !e.now.Before(o.expires.Add(5 * time.Second)):
			// The hard cap plus grace passed without the server closing the offer (no
			// withdrawal, no accept result): the app clears it. Offers the driver never saw
			// are expected to end this way and are counted as missed instead.
			if (!o.answered && !o.missed) || (o.answered && o.accept) {
				e.M.ExtOfferTimedOut++
			}
			e.releaseOffer(id, o)
		}
	}
}

func (e *Engine) releaseOffer(id string, o *extOffer) {
	delete(e.extOffers, id)
	if d := e.drivers[o.driver]; d.State == Offered && d.offer == id {
		d.State, d.offer = Available, ""
	}
}

func (e *Engine) applyEvent(ev PlatformEvent) {
	switch ev.Kind {
	case EvBooked:
		q := e.reqs[ev.Req]
		q.tripID = ev.TripID
		e.trips[ev.TripID] = q.ID
		if at, ok := e.early[ev.TripID]; ok { // the offer overtook the CreateTrip response
			delete(e.early, ev.TripID)
			e.firstOffer(q, at)
		}
		if q.state == cancelled { // the rider gave up before the booking returned
			e.plat.Cancel(ev.TripID, "RIDER", "PATIENCE")
		}
	case EvBookFailed:
		e.M.ExtBookFailed++
		if q := e.reqs[ev.Req]; q.state == searching {
			q.state = cancelled
		}
	case EvOfferCreated:
		e.offerArrived(ev)
	case EvOfferWithdrawn:
		if o, ok := e.extOffers[ev.OfferID]; ok && !(o.answered && o.accept) {
			e.releaseOffer(ev.OfferID, o)
		}
	case EvAccepted:
		e.accepted(ev)
	case EvAcceptRejected:
		e.M.ExtAcceptRejected++
		if o, ok := e.extOffers[ev.OfferID]; ok {
			e.releaseOffer(ev.OfferID, o)
		}
	case EvTripUpdated:
		e.M.ExtTripUpdates++
		if qi, ok := e.trips[ev.TripID]; ok && (ev.State == "NO_DRIVER" || ev.State == "CANCELLED") {
			if q := e.reqs[qi]; q.state == searching {
				q.state = cancelled
				e.M.ExtNoDriver++
			}
		}
	}
}

func (e *Engine) offerArrived(ev PlatformEvent) {
	i, ok := driverIndex(ev.DriverID)
	if !ok || int(i) >= len(e.drivers) {
		e.M.ExtUnknownDriver++
		return
	}
	if _, dup := e.extOffers[ev.OfferID]; dup {
		return // replayed frame
	}
	d := e.drivers[i]
	if d.State != Available {
		// The platform offered a driver the simulator knows is not free: offline, on a
		// trip or holding another offer. Some of this is the hint staleness S-03 measures;
		// offers to drivers on a trip should be zero.
		switch d.State {
		case Offered:
			e.M.ExtOfferWhileOffered++
		case ToPickup, OnTrip:
			e.M.ExtOfferToBusy++
		default:
			e.M.ExtOfferToOffline++
		}
		return
	}
	at := ev.At
	if at.IsZero() {
		at = time.Now()
	}
	if qi, known := e.trips[ev.TripID]; known {
		q := e.reqs[qi]
		e.firstOffer(q, at)
		q.tried[d.ID] = true
		e.checkAirportOrder(q, d)
	} else if _, seen := e.early[ev.TripID]; !seen && ev.TripID != "" {
		// Dispatch can be faster than the CreateTrip response; keep the time so the
		// fastest offers are not missing from time to first offer.
		if len(e.early) > 100_000 {
			clear(e.early) // offers for trips this run never booked; keep the map bounded
		}
		e.early[ev.TripID] = at
	}
	eta := ev.EtaS
	if eta == 0 {
		eta = geo.Distance(d.Pos, ev.Pickup) * e.P.RoadFactor / (e.P.RankSpeedMps * e.sf)
	}
	o := &extOffer{id: ev.OfferID, trip: ev.TripID, driver: d.ID, etaS: eta, expires: e.simTime(ev.HardCap)}
	if ev.HardCap.IsZero() {
		o.expires = e.now.Add(e.P.OfferTimeout)
	}
	if e.r.Float64() < e.P.MissRate {
		o.missed = true
		e.M.OffersMissed++
	} else {
		o.decideAt = e.now.Add(min(e.P.OfferTimeout, lognormal(e.r, e.P.ResponseMedian, 0.6)))
		p := (e.P.AcceptBase - e.P.AcceptPerMin*math.Max(0, eta/60-3)) * d.bias
		o.accept = e.r.Float64() < math.Max(0.05, math.Min(0.98, p))
	}
	d.State, d.offer = Offered, ev.OfferID
	e.extOffers[ev.OfferID] = o
	e.M.OffersSent++
}

// firstOffer records time to first offer on the wall clock, not the 1 s tick: booking
// call → offer received by the driver's app. It includes CreateQuotes, CreateTrip and
// delivery, so it bounds the server-side TripRequested → OfferSent time from above.
func (e *Engine) firstOffer(q *Request, at time.Time) {
	q.offers++
	if !q.firstOffer.IsZero() {
		return
	}
	q.firstOffer = e.now
	e.M.TimeToFirstOffer.Record(time.Duration(float64(at.Sub(q.wallCreated)) * e.speed()))
}

func (e *Engine) accepted(ev PlatformEvent) {
	o, ok := e.extOffers[ev.OfferID]
	if !ok {
		e.M.ExtLateAccept++ // the app already cleared the offer; the server assigned anyway
		return
	}
	delete(e.extOffers, ev.OfferID)
	d := e.drivers[o.driver]
	trip := ev.TripID
	if trip == "" {
		trip = o.trip
	}
	qi, known := e.trips[trip]
	if !known {
		e.M.ExtUnknownTrip++
		d.State, d.offer = Available, ""
		return
	}
	q := e.reqs[qi]
	if q.state == cancelled || q.state == done {
		// Assigned after the rider cancelled: the cancel and the accept crossed.
		e.M.ExtAssignedAfterCancel++
		d.State, d.offer = Available, ""
		return
	}
	// Invariant 1 (NFR §3) as the simulator sees it: one driver per trip, one trip per driver.
	if other, busy := e.busy[d.ID]; busy && other != q.ID {
		e.M.DoubleAssignments++ // the driver keeps the trip the simulator already gave them
		d.offer = ""
		return
	}
	if q.driver >= 0 && q.driver != d.ID {
		e.M.DoubleAssignments++
		d.State, d.offer = Available, ""
		return
	}
	d.offer = ""
	e.assign(q, d, o.etaS)
}
