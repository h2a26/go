package app

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/driverstate"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/services/location/internal/domain"
	"github.com/h2a26/go/services/location/internal/geo"
)

// Reconcile outcomes (rh_location_reconciled_total{outcome}).
const (
	OutcomeSet       = "set"
	OutcomeUnchanged = "unchanged"
	OutcomeLeft      = "left_offered"
	OutcomeConflict  = "conflict"
)

// Reconcile sets a driver's state from trip and driver-supply (state reconciler, TSD
// §5.5; resolves HLA gap F3). It reads the state version first, asks both services, and
// writes with state_force.lua only if the version is unchanged, so a concurrent CAS
// always wins; on a conflict it asks again, up to three times. It also restores
// driver-supply's attributes (tier_mask, cash_ok, pending_offline), which a cache loss
// takes with the hash. An error means trip or driver-supply could not answer: the
// driver stays as they are (unknown is never dispatched) and the caller retries.
func (s *Service) Reconcile(ctx context.Context, driverID string) (string, error) {
	for attempt := 0; ; attempt++ {
		outcome, err := s.reconcileOnce(ctx, driverID)
		if err != nil {
			s.m.reconciled.Add(ctx, 1, kv("outcome", "error"))
			return "", err
		}
		if outcome == OutcomeConflict && attempt < 2 {
			continue
		}
		s.m.reconciled.Add(ctx, 1, kv("outcome", outcome))
		return outcome, nil
	}
}

func (s *Service) reconcileOnce(ctx context.Context, driverID string) (string, error) {
	snaps, err := s.Index.Positions(ctx, []string{driverID})
	if err != nil {
		return "", err
	}
	snap := snaps[0]
	// An ID trip or driver-supply rejects or does not know is no driver of theirs: no
	// trip, offline (fleet-simulator IDs, a deleted account).
	trip, err := s.TripSvc.ActiveTrip(ctx, driverID)
	if k := apperr.KindOf(err); k == apperr.NotFound || k == apperr.Invalid {
		trip, err = ActiveTrip{}, nil
	}
	if err != nil {
		return "", fmt.Errorf("trip: %w", err)
	}
	st, err := s.Supply.OnlineStatus(ctx, driverID)
	if k := apperr.KindOf(err); k == apperr.NotFound || k == apperr.Invalid {
		st, err = SupplyStatus{}, nil
	}
	if err != nil {
		return "", fmt.Errorf("driver-supply: %w", err)
	}
	facts := domain.Facts{Online: st.Online, PendingOffline: st.PendingOffline}
	if trip.TripID != "" {
		facts.Phase = domain.PhaseOfTripState(trip.State)
	}
	d := domain.Decide(snap.State, facts)
	attrs := driverstate.Attrs{TierMask: &st.TierMask, CashOK: &st.CashOK, PendingOffline: &st.PendingOffline}

	outcome := OutcomeSet
	switch {
	case d.Leave:
		outcome = OutcomeLeft
		if _, err := s.Index.SetAttrs(ctx, driverID, attrs); err != nil {
			return "", err
		}
	case d.To == snap.State:
		outcome = OutcomeUnchanged
		if _, err := s.Index.SetAttrs(ctx, driverID, attrs); err != nil {
			return "", err
		}
	case d.To == driverstate.Offline && snap.State == driverstate.Missing:
		outcome = OutcomeUnchanged // no hash is offline already
	default:
		c := driverstate.CAS{To: d.To, HonourPendingOffline: true, Attrs: attrs, CreateTTL: s.Params.CreateTTL}
		res, err := s.Index.Force(ctx, driverID, snap.Ver, c)
		if err != nil {
			return "", err
		}
		if !res.OK {
			return OutcomeConflict, nil
		}
		slog.InfoContext(ctx, "driver state reconciled", obs.DriverID(driverID), "from", string(snap.State),
			"state", string(res.State), "state_ver", res.Ver, "trip_state", trip.State, "online", st.Online)
	}
	if facts.Phase.Active() {
		cur, err := s.Trips.DriverTrip(ctx, driverID)
		if err != nil {
			return "", err
		}
		if cur.TripID != trip.TripID || cur.Phase != facts.Phase || cur.Round != trip.Round {
			if err := s.Trips.SetDriverTrip(ctx, driverID, domain.DriverTrip{TripID: trip.TripID, RiderID: trip.RiderID, Phase: facts.Phase, Round: trip.Round},
				s.Params.TripActiveTTL); err != nil {
				return "", err
			}
		}
	}
	return outcome, nil
}

// SweepActive reconciles every driver drvtrip says is on a trip (the 5-minute sweep,
// TSD §5.5), catching trips whose end event was lost. It returns how many it checked.
func (s *Service) SweepActive(ctx context.Context) (int, error) {
	ids, err := s.Trips.DriversOnTrips(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, id := range ids {
		if ctx.Err() != nil {
			return n, ctx.Err()
		}
		if _, err := s.Reconcile(ctx, id); err != nil {
			slog.WarnContext(ctx, "sweep: reconcile failed", obs.DriverID(id), obs.Err(err))
			continue
		}
		n++
	}
	return n, nil
}

// SampleSupply counts available drivers per res-7 cell and tier into sup7:{cell}:{minute}
// for pricing's surge (supply sampler, TSD §5.7). The same scan finds drivers stuck in
// unknown with a live position and queues them again, the safety net for a lost
// reconcile request. It returns the number of available drivers counted.
func (s *Service) SampleSupply(ctx context.Context) (int, error) {
	now := s.now()
	counts := map[string]map[string]int{}
	total, unknown := 0, 0
	var stuck []string
	err := s.Index.ScanDrivers(ctx, func(batch []driverstate.Position) error {
		for _, p := range batch {
			if !p.HasPosition() || now.Sub(p.At) > s.Params.FreshFor {
				continue
			}
			if p.State == driverstate.Unknown {
				unknown++
				stuck = append(stuck, p.DriverID)
				continue
			}
			if p.State != driverstate.Available || p.SuspectUntil.After(now) {
				continue
			}
			cell := geo.Cell(geo.Point{LatE7: p.LatE7, LngE7: p.LngE7}, geo.ResSupply)
			if counts[cell] == nil {
				counts[cell] = map[string]int{}
			}
			for _, t := range s.types().Names(p.TierMask) {
				counts[cell][t]++
			}
			total++
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	if err := s.Samples.WriteSupply(ctx, now.Truncate(time.Minute), counts, s.Params.SupplyTTL); err != nil {
		return 0, err
	}
	s.m.unknown.Record(ctx, int64(unknown))
	for _, id := range stuck {
		if err := s.Queue.Enqueue(ctx, id, "unknown_sweep"); err != nil {
			return total, err
		}
	}
	return total, nil
}
