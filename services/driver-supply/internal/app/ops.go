package app

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"

	supplyv1 "github.com/h2a26/go/gen/rh/driversupply/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/services/driver-supply/internal/domain"
)

// ActionRequest is a suspension or deactivation (DRV-BR-08: reason, evidence, appeal).
type ActionRequest struct {
	DriverID, Reason, Evidence, CaseID, Actor string
}

// Suspend adds a suspension reason and takes the driver offline; an active trip finishes.
func (s *Service) Suspend(ctx context.Context, r ActionRequest) (domain.Action, domain.Status, error) {
	if err := checkAction(r); err != nil {
		return domain.Action{}, "", err
	}
	now := s.now()
	var a domain.Action
	err := s.Store.Tx(ctx, func(tx Tx) error {
		d, err := tx.Driver(ctx, r.DriverID, true)
		if err != nil {
			return err
		}
		if a, err = s.suspend(ctx, tx, d, r, now); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return domain.Action{}, "", err
	}
	s.forceOffline(ctx, r.DriverID, domain.OfflineSuspended)
	return a, domain.Suspended, nil
}

func (s *Service) suspend(ctx context.Context, tx Tx, d domain.Driver, r ActionRequest, now time.Time) (domain.Action, error) {
	if !domain.CanSuspend(d.Status) {
		return domain.Action{}, illegal("only an active or suspended driver can be suspended; status " + string(d.Status))
	}
	p := s.params()
	a := domain.Action{ID: uuid.NewString(), DriverID: d.ID, Kind: domain.Suspend, Reason: r.Reason, Evidence: r.Evidence,
		CaseID: r.CaseID, Actor: r.Actor, AppealUntil: now.Add(p.AppealWindow), At: now, ParamsVersion: p.Ref}
	if err := tx.InsertAction(ctx, a); err != nil {
		return a, err
	}
	d.Status = domain.Suspended
	if err := tx.UpdateDriver(ctx, d, now); err != nil {
		return a, err
	}
	slog.InfoContext(ctx, "driver suspended", "driver_id", d.ID, "action_id", a.ID, "reason", a.Reason, "actor", a.Actor)
	return a, tx.Publish(ctx, Event{d.ID, &supplyv1.DriverSuspended{DriverId: d.ID, ActionId: a.ID, ReasonCode: a.Reason,
		EvidenceCategory: a.Evidence, CaseId: a.CaseID, AtMs: now.UnixMilli()}})
}

// Reactivate resolves one suspension; the driver is ACTIVE again when none remain.
func (s *Service) Reactivate(ctx context.Context, driverID, actionID, actor string) (domain.Action, domain.Status, error) {
	if actor == "" {
		return domain.Action{}, "", apperr.New(apperr.Invalid, "", "actor is required")
	}
	now := s.now()
	var a domain.Action
	var status domain.Status
	err := s.Store.Tx(ctx, func(tx Tx) error {
		d, err := tx.Driver(ctx, driverID, true)
		if err != nil {
			return err
		}
		if a, err = s.reactivate(ctx, tx, d, actionID, actor, now); err != nil {
			return err
		}
		d, err = tx.Driver(ctx, driverID, false)
		status = d.Status
		return err
	})
	return a, status, err
}

func (s *Service) reactivate(ctx context.Context, tx Tx, d domain.Driver, suspensionID, actor string, now time.Time) (domain.Action, error) {
	if d.Status != domain.Suspended {
		return domain.Action{}, illegal("driver is not suspended")
	}
	acts, err := tx.Actions(ctx, d.ID)
	if err != nil {
		return domain.Action{}, err
	}
	found, ok := standing(acts, suspensionID)
	if !ok || found.Kind != domain.Suspend {
		return domain.Action{}, apperr.New(apperr.NotFound, domain.ReasonActionNotFound, "no open suspension with that id")
	}
	return s.undo(ctx, tx, &d, acts, found, actor, "", now)
}

// Deactivate ends the driver's account (final; appeal path recorded).
func (s *Service) Deactivate(ctx context.Context, r ActionRequest) (domain.Action, error) {
	if err := checkAction(r); err != nil {
		return domain.Action{}, err
	}
	now := s.now()
	p := s.params()
	a := domain.Action{ID: uuid.NewString(), DriverID: r.DriverID, Kind: domain.Deactivate, Reason: r.Reason, Evidence: r.Evidence,
		CaseID: r.CaseID, Actor: r.Actor, AppealUntil: now.Add(p.AppealWindow), At: now, ParamsVersion: p.Ref}
	err := s.Store.Tx(ctx, func(tx Tx) error {
		d, err := tx.Driver(ctx, r.DriverID, true)
		if err != nil {
			return err
		}
		if d.Status == domain.Deactivated {
			return illegal("already deactivated")
		}
		if err := tx.InsertAction(ctx, a); err != nil {
			return err
		}
		d.Status = domain.Deactivated
		if err := tx.UpdateDriver(ctx, d, now); err != nil {
			return err
		}
		return tx.Publish(ctx, Event{d.ID, &supplyv1.DriverDeactivated{DriverId: d.ID, ActionId: a.ID, ReasonCode: a.Reason,
			CaseId: a.CaseID, AtMs: now.UnixMilli()}})
	})
	if err != nil {
		return domain.Action{}, err
	}
	slog.InfoContext(ctx, "driver deactivated", "driver_id", r.DriverID, "action_id", a.ID, "reason", a.Reason, "actor", a.Actor)
	s.forceOffline(ctx, r.DriverID, domain.OfflineDeactivated)
	return a, nil
}

// ActorTrustSafety took the suspensions that come from trust-safety (trust-safety TSD §13.2);
// their evidence is domain.EvidenceSafetyCase.
const ActorTrustSafety = "trust-safety"

// RiskFlagged applies trust-safety's flag (TSD §4, sup-safety): it is kept for the local
// risk fallback; a driver's SUSPEND_DRIVER suspends with the case reference, and clearing
// it resolves that suspension. Redeliveries change nothing. A driver on a trip finishes it.
func (s *Service) RiskFlagged(ctx context.Context, f RiskFlag) error {
	now := s.now()
	suspended := false
	err := s.Store.Tx(ctx, func(tx Tx) error {
		changed, actionID, err := tx.PutRiskFlag(ctx, f)
		if err != nil || !changed || f.SubjectType != "DRIVER" || f.Action != "SUSPEND_DRIVER" {
			return err
		}
		d, err := tx.Driver(ctx, f.SubjectID, true)
		if apperr.KindOf(err) == apperr.NotFound {
			return nil
		}
		if err != nil {
			return err
		}
		if f.Cleared {
			if actionID == "" || d.Status != domain.Suspended {
				return nil
			}
			_, err := s.reactivate(ctx, tx, d, actionID, ActorTrustSafety, now)
			if apperr.KindOf(err) == apperr.NotFound {
				return nil // ops resolved that suspension already
			}
			return err
		}
		if !domain.CanSuspend(d.Status) {
			return nil
		}
		a, err := s.suspend(ctx, tx, d, ActionRequest{DriverID: d.ID, Reason: domain.ShownReason(f.Reason), Evidence: domain.EvidenceSafetyCase,
			CaseID: f.CaseID, Actor: ActorTrustSafety}, now)
		if err != nil {
			return err
		}
		suspended = true
		return tx.SetRiskFlagAction(ctx, f.ID, a.ID)
	})
	if err == nil && suspended {
		s.forceOffline(ctx, f.SubjectID, domain.OfflineSuspended)
	}
	return err
}
