package app

import (
	"context"
	"log/slog"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/driverstate"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/services/location/internal/domain"
)

// TripEvent is a trip lifecycle event as the state applier sees it.
type TripEvent struct {
	Phase    domain.Phase // assigned, arrived, on_trip or ended
	TripID   string
	DriverID string
	RiderID  string // DriverAssigned only
	FinalSeq uint64 // TripCompleted only
	// Round is the assignment's search_round (DriverAssigned, DriverUnassigned); 0 when the
	// event does not say.
	Round int
}

// ApplyTripEvent moves the driver's state for a trip event (state applier, TSD §5.4) and
// records the phase in drvtrip:{driver}.
//
// Events of one trip arrive in order, but a driver's consecutive trips sit on different
// partitions, so the end of trip A can arrive after the assignment of trip B. drvtrip
// decides: an event for a trip other than the recorded one is stale and skipped, except
// an assignment, which always wins (a driver has one active assignment, ADR-0009). The
// CAS carries the state_ver read before drvtrip, so an assignment applied in between
// fails it and the event is looked at again.
//
// A driver can also get the same trip twice, when the driver after them cancels too. Round
// tells the two assignments apart: an event of an earlier round is stale, and an assignment
// in a later round applies although the earlier one has ended.
func (s *Service) ApplyTripEvent(ctx context.Context, e TripEvent) error {
	if e.DriverID == "" || e.TripID == "" {
		return nil // cancelled before a driver was assigned
	}
	tr := domain.TransitionTo(e.Phase)
	if tr.To == driverstate.Missing {
		return apperr.New(apperr.Invalid, "", "unknown phase "+string(e.Phase))
	}
	for attempt := 0; ; attempt++ {
		snaps, err := s.Index.Positions(ctx, []string{e.DriverID})
		if err != nil {
			return err
		}
		snap := snaps[0]
		cur, err := s.Trips.DriverTrip(ctx, e.DriverID)
		if err != nil {
			return err
		}
		if cur.TripID == e.TripID {
			if e.Round > 0 && e.Round < cur.Round {
				return nil // the driver has the trip again since
			}
			again := e.Phase == domain.PhaseAssigned && cur.Round > 0 && e.Round > cur.Round
			if !again && cur.Phase.Rank() >= e.Phase.Rank() {
				return nil // applied already (redelivery)
			}
		}
		if e.Phase != domain.PhaseAssigned && cur.TripID != e.TripID {
			if cur.TripID == "" {
				// drvtrip is gone (cache loss or expiry): trip and driver-supply decide.
				return s.queue(ctx, e.DriverID, "applier_no_trip")
			}
			slog.InfoContext(ctx, "trip event for a previous trip skipped", obs.DriverID(e.DriverID), obs.TripID(e.TripID),
				"phase", string(e.Phase))
			return nil
		}

		res, err := s.Index.CAS(ctx, e.DriverID, driverstate.CAS{From: tr.From, To: tr.To, Ver: snap.Ver, HonourPendingOffline: tr.Honour})
		if err != nil {
			return err
		}
		if !res.OK && res.State != tr.To && res.Ver != snap.Ver {
			if attempt < 3 {
				continue // changed under us: look again
			}
			// Still changing: drvtrip may belong to another trip by now, so leave it and
			// let the reconciler ask trip.
			return s.queue(ctx, e.DriverID, "applier_busy")
		}
		if !res.OK && res.State != tr.To && (e.Phase != domain.PhaseEnded || res.State != driverstate.Offline) {
			s.m.conflicts.Add(ctx, 1, kv("phase", string(e.Phase)))
			slog.WarnContext(ctx, "driver state conflict", obs.DriverID(e.DriverID), obs.TripID(e.TripID),
				"phase", string(e.Phase), "state", string(res.State))
			if err := s.queue(ctx, e.DriverID, "applier_conflict"); err != nil {
				return err
			}
		}
		// Trip is the truth for drvtrip even when the state CAS missed: traces and rider
		// tracking follow the trip, and the reconciler repairs the state.
		next := domain.DriverTrip{TripID: e.TripID, RiderID: cur.RiderID, Phase: e.Phase, Round: cur.Round}
		if e.Phase == domain.PhaseAssigned || cur.TripID != e.TripID {
			next.RiderID, next.Round = e.RiderID, e.Round
		}
		ttl := s.Params.TripActiveTTL
		if e.Phase == domain.PhaseEnded {
			next.FinalSeq, ttl = e.FinalSeq, s.Params.TripEndedTTL
		}
		if err := s.Trips.SetDriverTrip(ctx, e.DriverID, next, ttl); err != nil {
			return err
		}
		if res.OK {
			slog.InfoContext(ctx, "driver state changed", obs.DriverID(e.DriverID), obs.TripID(e.TripID),
				"phase", string(e.Phase), "state", string(res.State), "state_ver", res.Ver)
		}
		// The trace already expires TraceTTL after its last point. Archiving it to S3 at
		// the end of the trip (TSD §5.3) waits for the S3 adapter.
		return nil
	}
}

// DriverWentOffline clears drvtrip:{driver} once no trip is running (TSD §5.4).
func (s *Service) DriverWentOffline(ctx context.Context, driverID string) error {
	cur, err := s.Trips.DriverTrip(ctx, driverID)
	if err != nil || cur.TripID == "" || cur.Phase.Active() {
		return err
	}
	return s.Trips.DeleteDriverTrip(ctx, driverID)
}

func (s *Service) queue(ctx context.Context, driverID, cause string) error {
	if err := s.Queue.Enqueue(ctx, driverID, cause); err != nil {
		return apperr.Wrap(apperr.Unavailable, "", err)
	}
	return nil
}
