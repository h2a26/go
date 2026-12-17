package events

import (
	"context"
	"log/slog"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"

	locationv1 "github.com/h2a26/go/gen/rh/location/v1"
	safetyv1 "github.com/h2a26/go/gen/rh/safety/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/geo"
	"github.com/h2a26/go/internal/kafkax"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/services/trust-safety/internal/app"
	"github.com/h2a26/go/services/trust-safety/internal/cellspeed"
	"github.com/h2a26/go/services/trust-safety/internal/domain"
	"github.com/h2a26/go/services/trust-safety/internal/ridecheck"
)

// Ride check's topics (TSD §5.3, §13.6).
const (
	TopicPings     = "location.driver.ping.v1"
	TopicRideTrips = app.TopicRideTrips
)

var (
	tripStarted     = name(&tripv1.TripStarted{})
	locationPing    = name(&locationv1.LocationPing{})
	rideTripStarted = name(&safetyv1.RideTripStarted{})
	rideTripEnded   = name(&safetyv1.RideTripEnded{})
)

// Router handles trip.trip.lifecycle.v1 for ts-trip-router: trips under ride check start
// and end, re-keyed by driver onto safety.ridecheck.trips.v1; completions far from the
// destination and riders' cancels after assignment are counted (TSD §13.10).
func Router(svc *app.Service) kafkax.Handler {
	return func(ctx context.Context, r *kgo.Record) error {
		switch kafkax.Header(r, kafkax.HeaderType) {
		case tripStarted:
			var e tripv1.TripStarted
			if err := decode(r, &e); err != nil {
				return err
			}
			return svc.TripStarted(ctx, e.GetTripId(), e.GetDriverId(), time.UnixMilli(e.GetAtMs()).UTC())
		case tripCompleted:
			var e tripv1.TripCompleted
			if err := decode(r, &e); err != nil {
				return err
			}
			if err := svc.TripFinished(ctx, e.GetTripId(), time.UnixMilli(e.GetAtMs()).UTC()); err != nil {
				return err
			}
			var final *geo.Point
			if f := e.GetFinalPoint(); f != nil {
				p := geo.FromE7(f.GetLatE7(), f.GetLngE7())
				final = &p
			}
			return svc.TripCompleted(ctx, e.GetTripId(), e.GetDriverId(), final)
		case tripCancelled:
			var e tripv1.TripCancelled
			if err := decode(r, &e); err != nil {
				return err
			}
			if err := svc.TripFinished(ctx, e.GetTripId(), time.UnixMilli(e.GetAtMs()).UTC()); err != nil {
				return err
			}
			if e.GetActor() != "RIDER" || e.GetDriverId() == "" {
				return nil
			}
			return svc.RiderCancelled(ctx, e.GetTripId(), e.GetRiderId(), e.GetDriverId())
		}
		return nil
	}
}

// RideCheck is ts-ridecheck: it joins the pings and the trips of the partitions it owns
// (the same numbers of both topics) and sums cell speeds.
type RideCheck struct {
	Svc   *app.Service
	Mon   *ridecheck.Monitor
	Cells *cellspeed.Cells
	// Partitions is the partition count of both topics.
	Partitions int
	// Now stamps a ping the gateway gave no receive time.
	Now func() time.Time
}

func trip(driverID, tripID, riderID, polyline string) ridecheck.Trip {
	t := ridecheck.Trip{DriverID: driverID, TripID: tripID, RiderID: riderID}
	if polyline != "" {
		t.Route, _ = geo.DecodePolyline(polyline, 6)
	}
	return t
}

// Assigned loads the trips under way of the drivers whose partitions this instance now
// owns, and forgets the rest; the topic then brings starts and ends from its offsets.
func (rc *RideCheck) Assigned(ctx context.Context, assigned map[string][]int32) {
	owned := map[int]bool{}
	for _, p := range assigned[TopicPings] {
		owned[int(p)] = true
	}
	mine := func(driverID string) bool { return owned[kafkax.PartitionFor([]byte(driverID), rc.Partitions)] }
	rc.Mon.Forget(mine)
	trips, err := rc.Svc.RideTrips(ctx)
	if err != nil {
		// The trips' own records still arrive; only trips already under way are missed.
		slog.ErrorContext(ctx, "ride check: loading trips under way failed", obs.Err(err))
		return
	}
	for _, t := range trips {
		if mine(t.DriverID) {
			rc.Mon.Start(trip(t.DriverID, t.TripID, t.RiderID, t.Polyline))
		}
	}
	slog.InfoContext(ctx, "ride check assigned", "partitions", len(owned), "trips", rc.Mon.Watching())
}

// Handle is the consumer's handler.
func (rc *RideCheck) Handle(ctx context.Context, r *kgo.Record) error {
	switch kafkax.Header(r, kafkax.HeaderType) {
	case rideTripStarted:
		var e safetyv1.RideTripStarted
		if err := decode(r, &e); err != nil {
			return err
		}
		rc.Mon.Start(trip(e.GetDriverId(), e.GetTripId(), e.GetRiderId(), e.GetPolyline()))
	case rideTripEnded:
		var e safetyv1.RideTripEnded
		if err := decode(r, &e); err != nil {
			return err
		}
		rc.Mon.End(e.GetDriverId(), e.GetTripId())
	case locationPing:
		var m locationv1.LocationPing
		if err := decode(r, &m); err != nil {
			return err
		}
		return rc.ping(ctx, &m)
	}
	return nil
}

func (rc *RideCheck) ping(ctx context.Context, m *locationv1.LocationPing) error {
	pt := m.GetPoint()
	if pt.GetIsMock() {
		return nil // integrity's concern (T5), not a ride check
	}
	at := rc.Now()
	if ms := m.GetGwReceivedAtMs(); ms > 0 {
		at = time.UnixMilli(ms)
	}
	p := geo.FromE7(pt.GetLatE7(), pt.GetLngE7())
	kmh := float64(pt.GetSpeedDmps()) * 0.36 // decimetres per second
	if rc.Cells != nil {
		rc.Cells.Add(p, kmh, at)
	}
	for _, d := range rc.Mon.Ping(m.GetDriverId(), p, kmh, at, rc.Svc.RideThresholds()) {
		if d.Kind == domain.CheckLongStop && rc.Cells != nil && rc.Cells.Jammed(ctx, p, at) {
			rc.Mon.Snooze(d.Trip.DriverID, at)
			continue
		}
		if _, err := rc.Svc.PromptRideCheck(ctx, d.Trip.TripID, d.Trip.RiderID, d.Trip.DriverID, d.Kind); err != nil {
			rc.Mon.Unfire(d.Trip.DriverID, d.Kind) // the retry detects it again
			return err
		}
	}
	return nil
}
