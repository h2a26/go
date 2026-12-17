package app

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/h2a26/go/internal/geo"
	"github.com/h2a26/go/internal/outbox"
	"github.com/h2a26/go/services/trust-safety/internal/domain"
	"github.com/h2a26/go/services/trust-safety/internal/store"
)

// Integrity signals on inputs trust-safety already receives (slice T5a, TSD §13.10).

var fraudN, _ = meter.Int64Counter("rh_safety_fraud_cases_total", metric.WithDescription("Fraud and review cases opened by a signal"))

// RiskRules is the risk rule set in force.
func (s *Service) RiskRules() domain.RiskRules {
	if s.RuleSet != nil {
		return s.RuleSet.Value()
	}
	return s.Rules
}

// fraudCase opens the case for a signal, at most one open per driver, rider and signal;
// created is false when one is open already.
func (s *Service) fraudCase(ctx context.Context, tx pgx.Tx, kind, signal, driverID, riderID, why string, priority int, now time.Time) (store.Case, bool, error) {
	p := s.params()
	ack, resolve := p.Due(priority, now)
	c, created, err := store.InsertCase(ctx, tx, store.Case{ID: uuid.NewString(), Kind: kind, Priority: priority, State: domain.Open,
		DriverID: driverID, RiderID: riderID, Signal: signal, AckBy: ack, ResolveBy: resolve, Opened: now,
		ParamsVersion: joinRefs(p.Ref, s.RiskRules().Ref)})
	if err != nil || !created {
		return c, false, err
	}
	if err := store.AppendEvent(ctx, tx, c.ID, store.Event{Type: "OPENED", Actor: "trust-safety", Text: why, At: now}); err != nil {
		return c, false, err
	}
	return c, true, outbox.Write(ctx, tx, caseMsg(c.ID, opened(c)))
}

func joinRefs(a, b string) string {
	if a == "" || b == "" {
		return a + b
	}
	return a + "," + b
}

func (s *Service) opened(ctx context.Context, c store.Case, signal string) {
	fraudN.Add(ctx, 1, metric.WithAttributes(attribute.String("signal", signal)))
	slog.InfoContext(ctx, "fraud signal", "case_id", c.ID, "signal", signal)
}

// MockLocation is a driver's ping marked mock (SAF-BR-01): a FRAUD case and, under the rule
// set, the driver suspended pending review.
func (s *Service) MockLocation(ctx context.Context, driverID string) error {
	if !isUUID(driverID) {
		return nil
	}
	now, rules := s.now(), s.RiskRules()
	var c store.Case
	created := false
	err := s.Store.InTx(ctx, func(tx pgx.Tx) error {
		var err error
		c, created, err = s.fraudCase(ctx, tx, domain.KindFraud, domain.SignalMock, driverID, "", "location pings marked mock (SAF-BR-01)", 3, now)
		if err != nil || !created || !rules.MockSuspends {
			return err
		}
		return s.raiseFlag(ctx, tx, c, domain.FlagMockLocation, domain.FlagMockLocation, "trust-safety", now)
	})
	if created {
		s.opened(ctx, c, domain.SignalMock)
	}
	return err
}

// ImpossibleSpeed is the rule set's hits of impossible speed in a driver's trace (SAF-BR-02):
// a FRAUD case for review, no action.
func (s *Service) ImpossibleSpeed(ctx context.Context, driverID string) error {
	if !isUUID(driverID) {
		return nil
	}
	now := s.now()
	var c store.Case
	created := false
	err := s.Store.InTx(ctx, func(tx pgx.Tx) error {
		var err error
		c, created, err = s.fraudCase(ctx, tx, domain.KindFraud, domain.SignalSpeed, driverID, "", "impossible speed in the trace (SAF-BR-02)", 3, now)
		return err
	})
	if created {
		s.opened(ctx, c, domain.SignalSpeed)
	}
	return err
}

// tripSignal counts a trip against its driver (SAF-BR-07) and opens the driver's review at
// the rule set's count.
func (s *Service) tripSignal(ctx context.Context, tx pgx.Tx, tripID, kind, driverID string, now time.Time) (bool, error) {
	added, err := store.AddTripSignal(ctx, tx, tripID, kind, driverID, now)
	if err != nil || !added {
		return false, err
	}
	rules := s.RiskRules()
	n, err := store.FlaggedTrips(ctx, tx, driverID, now.Add(-rules.FlaggedWindow))
	if err != nil || n < rules.FlaggedTrips {
		return false, err
	}
	p := s.params()
	ack, resolve := p.Due(3, now)
	c, created, err := store.InsertCase(ctx, tx, store.Case{ID: uuid.NewString(), Kind: domain.KindQuality, Priority: 3,
		State: domain.Open, DriverID: driverID, AckBy: ack, ResolveBy: resolve, Opened: now, ParamsVersion: joinRefs(p.Ref, rules.Ref)})
	if err != nil || !created {
		return false, err
	}
	if err := store.AppendEvent(ctx, tx, c.ID, store.Event{Type: "OPENED", Actor: "trust-safety",
		Text: "trips with detours or ended far from the destination (SAF-BR-07)", At: now}); err != nil {
		return false, err
	}
	return true, outbox.Write(ctx, tx, caseMsg(c.ID, opened(c)))
}

// TripCompleted counts a trip that ended far from its destination (SAF-BR-07).
func (s *Service) TripCompleted(ctx context.Context, tripID, driverID string, final *geo.Point) error {
	if final == nil || !isUUID(tripID) || !isUUID(driverID) {
		return nil
	}
	t, err := s.Trips.Get(ctx, tripID)
	if err != nil || t.Dropoff == nil {
		return err
	}
	if geo.Distance(*final, *t.Dropoff) <= s.RiskRules().FarEndM {
		return nil
	}
	return s.Store.InTx(ctx, func(tx pgx.Tx) error {
		_, err := s.tripSignal(ctx, tx, tripID, domain.TripFarEnd, driverID, s.now())
		return err
	})
}

// RiderCancelled is a rider's cancel after assignment (threat model TM-10): the pair's cancels
// at the rule set's count open a FRAUD case and block the pair.
func (s *Service) RiderCancelled(ctx context.Context, tripID, riderID, driverID string) error {
	if !isUUID(tripID) || !isUUID(riderID) || !isUUID(driverID) {
		return nil
	}
	now, rules := s.now(), s.RiskRules()
	var c store.Case
	created := false
	err := s.Store.InTx(ctx, func(tx pgx.Tx) error {
		added, err := store.AddPairCancel(ctx, tx, tripID, riderID, driverID, now)
		if err != nil || !added {
			return err
		}
		n, err := store.PairCancels(ctx, tx, riderID, driverID, now.Add(-rules.CancelWindow))
		if err != nil || n < rules.CancelPairs {
			return err
		}
		c, created, err = s.fraudCase(ctx, tx, domain.KindFraud, domain.SignalCancel, driverID, riderID,
			"rider cancelled after assignment with this driver repeatedly (TM-10)", 3, now)
		if err != nil || !created {
			return err
		}
		if _, err := store.AddBlock(ctx, tx, riderID, driverID, domain.BlockSafety, c.ID, now); err != nil {
			return err
		}
		return store.AppendEvent(ctx, tx, c.ID, store.Event{Type: "ACTION", Actor: "trust-safety", Text: domain.ActionBlockPair, At: now})
	})
	if created {
		s.dropBlocks(ctx, riderID)
		s.opened(ctx, c, domain.SignalCancel)
	}
	return err
}

// PurgeSignals deletes trip signals and cancels past their retention (ts-retention).
func (s *Service) PurgeSignals(ctx context.Context) (int64, error) {
	return store.PurgeSignals(ctx, s.Store.Pool, s.now().Add(-domain.SignalRetention))
}
