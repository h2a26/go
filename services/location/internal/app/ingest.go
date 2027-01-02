package app

import (
	"context"
	"log/slog"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/driverstate"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/services/location/internal/domain"
	"github.com/h2a26/go/services/location/internal/geo"
)

// ReasonBadPing is the reason for a ping the indexer cannot use.
const ReasonBadPing = "BAD_PING"

func validPing(p driverstate.Ping) error {
	if p.DriverID == "" || p.Received.IsZero() || !(geo.Point{LatE7: p.LatE7, LngE7: p.LngE7}).Valid() {
		return apperr.New(apperr.Invalid, ReasonBadPing, "ping needs driver_id, a receive time and a position")
	}
	return nil
}

// IndexPing puts a ping into the live index (geo indexer, TSD §5.1). A stale ping is
// counted and dropped; a ping for a driver with no hash creates it in state unknown and
// queues the driver for reconciliation; a mock or impossible-speed ping flags the driver
// suspect, which keeps them out of Nearby.
func (s *Service) IndexPing(ctx context.Context, p driverstate.Ping) error {
	if err := validPing(p); err != nil {
		return err
	}
	p.Cell9 = geo.Cell(geo.Point{LatE7: p.LatE7, LngE7: p.LngE7}, geo.ResIndex)
	prune := s.Params.PruneEvery > 0 && s.pings.Add(1)%uint64(s.Params.PruneEvery) == 0
	r, err := s.Index.IndexPing(ctx, p, s.Params.Ping, prune)
	if err != nil {
		return apperr.Wrap(apperr.Unavailable, "", err)
	}
	switch r.Status {
	case driverstate.PingStale:
		s.m.stale.Add(ctx, 1)
		return nil
	case driverstate.PingNew:
		if err := s.Queue.Enqueue(ctx, p.DriverID, "missing_hash"); err != nil {
			// The sampler re-queues drivers left unknown, so this is not lost.
			slog.WarnContext(ctx, "reconcile queue unavailable", obs.DriverID(p.DriverID), obs.Err(err))
		}
	}
	if r.Suspect != "" {
		s.m.suspect.Add(ctx, 1, kv("reason", r.Suspect))
		// For the operators only: trust-safety judges the same pings itself (its consumer
		// group ts-integrity, trust-safety TSD §13.10).
		slog.WarnContext(ctx, "suspect ping", obs.DriverID(p.DriverID), "reason", r.Suspect)
	}
	s.m.freshness.Record(ctx, s.now().Sub(p.Received).Seconds())
	return nil
}

// RecordTrace appends a ping to the driver's trip trace and sends the rider the
// driver's position (trace recorder and tracking fan-out, TSD §5.3). Pings of drivers not
// on a trip are ignored. Any seq is recorded, including a backlog sent after a gap;
// GetTrace sorts and dedupes.
func (s *Service) RecordTrace(ctx context.Context, p driverstate.Ping) error {
	if err := validPing(p); err != nil {
		return err
	}
	now := s.now()
	t, ok := s.tripMemo.get(p.DriverID, now, s.Params.TripCacheTTL)
	if !ok {
		var err error
		if t, err = s.Trips.DriverTrip(ctx, p.DriverID); err != nil {
			return apperr.Wrap(apperr.Unavailable, "", err)
		}
		s.tripMemo.put(p.DriverID, t, now, s.Params.TripCacheTTL)
	}
	if !t.Records(p.Seq) {
		return nil
	}
	at := p.Recorded
	if at.IsZero() {
		at = p.Received
	}
	_, newest, err := s.Traces.AppendTrace(ctx, t.TripID, domain.TracePoint{Seq: p.Seq, LatE7: p.LatE7, LngE7: p.LngE7,
		AtMs: at.UnixMilli(), AccuracyM: p.AccuracyM, Round: t.Round}, s.Params.TraceTTL)
	if err != nil {
		return apperr.Wrap(apperr.Unavailable, "", err)
	}
	if newest && t.Phase.Active() && t.RiderID != "" && s.throttle.allow(t.TripID, now, s.Params.FanoutEvery) {
		s.Outbound.DriverPosition(ctx, t.RiderID, t.TripID, driverstate.Position{DriverID: p.DriverID, LatE7: p.LatE7, LngE7: p.LngE7,
			HeadingDeg: p.HeadingDeg, At: p.Received, Seq: p.Seq}, now.Add(s.Params.FanoutTTL))
		s.m.positions.Add(ctx, 1)
	}
	return nil
}
