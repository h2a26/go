package engine

import (
	"sync/atomic"
	"time"

	"github.com/h2a26/go/tools/internal/stats"
)

// Metrics are what S-04 §5 judges.
type Metrics struct {
	Requests, Completed, CancelledSearching, CancelledByDriver int64
	OffersSent, OffersAccepted, OffersMissed                   int64
	NoCandidate, Unplaceable, Unroutable, Pings                int64
	L1Rejected, DoubleAssignments                              int64

	AirportJoined, AirportFromQueue, AirportOutsideQueue        int64
	AirportLostPlace, AirportShortTrips, AirportPriorityReentry int64
	AirportOutOfOrder                                           int64 // airport offers that passed over an eligible queued driver

	// External mode, seen from the simulator.
	ExtBookFailed, ExtAcceptRejected, ExtOfferTimedOut, ExtLateAccept int64
	ExtOfferWhileOffered, ExtOfferToBusy, ExtOfferToOffline           int64
	ExtUnknownDriver, ExtUnknownTrip, ExtTripUpdates, ExtNoDriver     int64
	ExtAssignedAfterCancel                                            int64
	Lag                                                               atomic.Int64 // ms behind wall clock in realtime mode

	TimeToFirstOffer *stats.Histogram
	TimeToAssign     *stats.Histogram
	EstPickup        *stats.Histogram // ranking estimate at assignment
	PickupWait       *stats.Histogram // assignment → actually picked up
	AirportQueueWait *stats.Histogram // joined the airport queue → assigned

	Result Result
}

// NewMetrics returns empty metrics.
func NewMetrics() *Metrics {
	return &Metrics{TimeToFirstOffer: stats.New(), TimeToAssign: stats.New(), EstPickup: stats.New(), PickupWait: stats.New(), AirportQueueWait: stats.New()}
}

// Result is the run summary.
type Result struct {
	Scenario string  `json:"scenario"`
	Minutes  float64 `json:"minutes"`
	// Fulfilment counts requests that got a driver, among requests made at least
	// 10 minutes before the end (later ones may still be searching).
	Eligible       int64                    `json:"eligible_requests"`
	Matched        int64                    `json:"matched"`
	Fulfilment     float64                  `json:"fulfilment"`
	OffersPerMatch float64                  `json:"offers_per_matched_trip"`
	AcceptanceRate float64                  `json:"acceptance_rate"`
	Counters       map[string]int64         `json:"counters"`
	Latency        map[string]stats.Summary `json:"latency"`
	OnlineAtEnd    int                      `json:"online_at_end"`
	BusyShareAtEnd float64                  `json:"busy_share_at_end"`
}

func (m *Metrics) finish(e *Engine) {
	cut := e.now.Add(-10 * time.Minute)
	var eligible, matched int64
	for _, q := range e.reqs {
		if q.Created.After(cut) {
			continue
		}
		eligible++
		if !q.assignedAt.IsZero() {
			matched++
		}
	}
	online, busy := 0, 0
	for _, d := range e.drivers {
		if d.State != Offline {
			online++
		}
		if d.State == ToPickup || d.State == OnTrip {
			busy++
		}
	}
	r := Result{Scenario: e.Sc.Name, Minutes: e.Sc.Minutes, Eligible: eligible, Matched: matched, OnlineAtEnd: online}
	if eligible > 0 {
		r.Fulfilment = float64(matched) / float64(eligible)
	}
	if m.OffersAccepted > 0 {
		r.OffersPerMatch = float64(m.OffersSent) / float64(m.OffersAccepted)
	}
	if m.OffersSent > 0 {
		r.AcceptanceRate = float64(m.OffersAccepted) / float64(m.OffersSent)
	}
	if online > 0 {
		r.BusyShareAtEnd = float64(busy) / float64(online)
	}
	r.Counters = map[string]int64{
		"requests": m.Requests, "completed": m.Completed, "cancelled_searching": m.CancelledSearching,
		"cancelled_by_driver": m.CancelledByDriver, "offers_sent": m.OffersSent, "offers_accepted": m.OffersAccepted,
		"offers_missed": m.OffersMissed, "no_candidate_searches": m.NoCandidate, "unplaceable_requests": m.Unplaceable,
		"unroutable": m.Unroutable, "pings": m.Pings, "l1_rejected": m.L1Rejected, "double_assignments": m.DoubleAssignments,
		"max_lag_ms": m.Lag.Load(),
	}
	r.Latency = map[string]stats.Summary{
		"time_to_first_offer": m.TimeToFirstOffer.Summarize(), "time_to_assign": m.TimeToAssign.Summarize(),
		"est_pickup": m.EstPickup.Summarize(), "pickup_wait": m.PickupWait.Summarize(),
	}
	if e.plat != nil {
		for k, v := range map[string]int64{
			"ext_book_failed": m.ExtBookFailed, "ext_accept_rejected": m.ExtAcceptRejected, "ext_offer_timed_out": m.ExtOfferTimedOut,
			"ext_late_accept": m.ExtLateAccept, "ext_offer_while_offered": m.ExtOfferWhileOffered, "ext_offer_to_busy": m.ExtOfferToBusy,
			"ext_offer_to_offline": m.ExtOfferToOffline, "ext_unknown_driver": m.ExtUnknownDriver, "ext_unknown_trip": m.ExtUnknownTrip,
			"ext_trip_updates": m.ExtTripUpdates, "ext_no_driver": m.ExtNoDriver, "ext_assigned_after_cancel": m.ExtAssignedAfterCancel,
		} {
			r.Counters[k] = v
		}
	}
	if e.ap != nil {
		airportCounters(e, r.Counters)
		r.Latency["airport_queue_wait"] = m.AirportQueueWait.Summarize()
	}
	m.Result = r
}
