package app

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	supplyv1 "github.com/h2a26/go/gen/rh/driversupply/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/services/driver-supply/internal/domain"
)

// checkAction refuses a staff action whose reason the driver could not be told (DRV-BR-12).
func checkAction(r ActionRequest) error {
	if r.Reason == "" || r.Evidence == "" || r.Actor == "" {
		return apperr.New(apperr.Invalid, "", "reason_code, evidence_category and actor are required")
	}
	if !slices.Contains(domain.ActionReasons, r.Reason) || !slices.Contains(domain.EvidenceCategories, r.Evidence) {
		return apperr.New(apperr.Invalid, domain.ReasonUnknownReason, "reason_code and evidence_category must be on the FSD's lists")
	}
	return nil
}

// RejectDriver refuses a driver in review (DRV-BR-14). With a reason about the car, the
// driver may add another one (AddVehicle).
func (s *Service) RejectDriver(ctx context.Context, r ActionRequest) (domain.Action, error) {
	if err := checkAction(r); err != nil {
		return domain.Action{}, err
	}
	now, p := s.now(), s.params()
	a := domain.Action{ID: uuid.NewString(), DriverID: r.DriverID, Kind: domain.Reject, Reason: r.Reason, Evidence: r.Evidence,
		Actor: r.Actor, AppealUntil: now.Add(p.AppealWindow), At: now, ParamsVersion: p.Ref}
	err := s.Store.Tx(ctx, func(tx Tx) error {
		d, err := tx.Driver(ctx, r.DriverID, true)
		if err != nil {
			return err
		}
		if d.Status != domain.InReview {
			return illegal("only a driver in review can be refused; status " + string(d.Status))
		}
		if err := tx.InsertAction(ctx, a); err != nil {
			return err
		}
		d.Status = domain.Rejected
		return tx.UpdateDriver(ctx, d, now)
	})
	if err != nil {
		return domain.Action{}, err
	}
	slog.InfoContext(ctx, "driver refused", "driver_id", r.DriverID, "action_id", a.ID, "reason", a.Reason, "actor", a.Actor)
	return a, nil
}

// undo appends the REACTIVATE that resolves found, sets the status that follows, and closes
// the action's open appeal as upheld, whoever resolved it (TSD §5.9).
func (s *Service) undo(ctx context.Context, tx Tx, d *domain.Driver, acts []domain.Action, found domain.Action, actor, note string, now time.Time) (domain.Action, error) {
	a := domain.Action{ID: uuid.NewString(), DriverID: d.ID, Kind: domain.Reactivate, Reason: found.Reason,
		Evidence: found.Evidence, CaseID: found.CaseID, Actor: actor, Resolves: found.ID, At: now}
	if err := tx.InsertAction(ctx, a); err != nil {
		return a, err
	}
	d.Status = domain.StatusAfterActions(append(slices.Clone(acts), a))
	if d.Status == domain.Active && d.ActivatedAt.IsZero() {
		d.Status = domain.DocumentsPending // never approved: the papers are sent and checked again
	}
	if err := tx.UpdateDriver(ctx, *d, now); err != nil {
		return a, err
	}
	if err := tx.CloseAppeal(ctx, found.ID, domain.AppealUpheld, actor, note, now); err != nil {
		return a, err
	}
	slog.InfoContext(ctx, "action resolved", "driver_id", d.ID, "action_id", found.ID, "action", string(found.Kind),
		"status", string(d.Status), "actor", actor)
	if found.Kind == domain.Reject {
		return a, nil // the driver was never approved: there is nothing to announce
	}
	return a, tx.Publish(ctx, Event{d.ID, &supplyv1.DriverReactivated{DriverId: d.ID, ActionId: found.ID, AtMs: now.UnixMilli()}})
}

func standing(acts []domain.Action, id string) (domain.Action, bool) {
	open := domain.Standing(acts)
	i := slices.IndexFunc(open, func(a domain.Action) bool { return a.ID == id })
	if i < 0 {
		return domain.Action{}, false
	}
	return open[i], true
}

// SubmitAppeal records the driver's request to look at an action again (DRV-BR-13).
func (s *Service) SubmitAppeal(ctx context.Context, driverID, actionID, text string) (DriverView, error) {
	text = strings.TrimSpace(text)
	if utf8.RuneCountInString(text) > domain.MaxAppealText {
		return DriverView{}, apperr.New(apperr.Invalid, "", "at most 1000 characters")
	}
	now := s.now()
	ap := domain.Appeal{ID: uuid.NewString(), ActionID: actionID, DriverID: driverID, State: domain.AppealOpen, CreatedAt: now}
	var sealed []byte
	if text != "" {
		var err error
		if sealed, err = s.Crypto.Seal([]byte(text), "appeal/"+ap.ID); err != nil {
			return DriverView{}, err
		}
	}
	var v DriverView
	err := s.Store.Tx(ctx, func(tx Tx) error {
		if _, err := tx.Driver(ctx, driverID, true); err != nil {
			return err
		}
		acts, err := tx.Actions(ctx, driverID)
		if err != nil {
			return err
		}
		a, ok := standing(acts, actionID)
		if !ok {
			return apperr.New(apperr.NotFound, domain.ReasonActionNotFound, "no such action in force")
		}
		if !now.Before(a.AppealUntil) {
			return apperr.New(apperr.FailedPrecondition, domain.ReasonAppealClosed, "the last day to ask has passed")
		}
		if err := tx.InsertAppeal(ctx, ap, sealed); err != nil {
			return err
		}
		v, err = view(ctx, tx, driverID, false)
		return err
	})
	if err == nil {
		slog.InfoContext(ctx, "appeal received", "driver_id", driverID, "action_id", actionID, "appeal_id", ap.ID)
	}
	return v, err
}

// OpenAppeal is an appeal with what the safety lead needs to decide it.
type OpenAppeal struct {
	Appeal domain.Appeal
	Action domain.Action
	Text   string
}

// ListAppeals lists open appeals, oldest first.
func (s *Service) ListAppeals(ctx context.Context, limit int) ([]OpenAppeal, error) {
	rows, err := s.Store.OpenAppeals(ctx, limit)
	if err != nil {
		return nil, err
	}
	out := make([]OpenAppeal, 0, len(rows))
	for _, r := range rows {
		o := OpenAppeal{Appeal: r.Appeal, Action: r.Action}
		if r.TextEnc != nil {
			b, err := s.Crypto.Open(r.TextEnc, "appeal/"+r.Appeal.ID)
			if err != nil {
				return nil, err
			}
			o.Text = string(b)
		}
		out = append(out, o)
	}
	return out, nil
}

// Decision is DecideAppeal's input.
type Decision struct {
	AppealID, Note, Actor string
	Uphold                bool
}

// DecideAppeal closes an appeal (DRV-BR-13): not by the person who took the action. Upheld
// undoes the action, except a suspension that belongs to a safety case, which trust-safety
// ends by clearing its flag.
func (s *Service) DecideAppeal(ctx context.Context, r Decision) (domain.Appeal, domain.Status, error) {
	if r.Actor == "" || r.Note == "" {
		return domain.Appeal{}, "", apperr.New(apperr.Invalid, "", "actor and note are required")
	}
	now := s.now()
	var ap domain.Appeal
	var status domain.Status
	err := s.Store.Tx(ctx, func(tx Tx) error {
		var err error
		if ap, err = tx.Appeal(ctx, r.AppealID); err != nil {
			return err
		}
		d, err := tx.Driver(ctx, ap.DriverID, true)
		if err != nil {
			return err
		}
		status = d.Status
		if ap, err = tx.Appeal(ctx, r.AppealID); err != nil { // read again under the driver's lock
			return err
		}
		acts, err := tx.Actions(ctx, d.ID)
		if err != nil {
			return err
		}
		found, ok := standing(acts, ap.ActionID)
		if ap.State != domain.AppealOpen || !ok {
			return apperr.New(apperr.FailedPrecondition, domain.ReasonAppealClosed, "this appeal is already decided")
		}
		if found.Actor == r.Actor {
			return apperr.New(apperr.PermissionDenied, domain.ReasonAppealOwnAction, "someone else must decide on your own action")
		}
		ap.DecidedAt = now
		if !r.Uphold {
			ap.State = domain.AppealRefused
			return tx.CloseAppeal(ctx, found.ID, ap.State, r.Actor, r.Note, now)
		}
		if found.Kind == domain.Suspend && found.Actor == ActorTrustSafety {
			return apperr.New(apperr.FailedPrecondition, domain.ReasonSafetyCaseOpen, "clear the flag in its safety case; that ends this suspension")
		}
		ap.State = domain.AppealUpheld
		_, err = s.undo(ctx, tx, &d, acts, found, r.Actor, r.Note, now)
		status = d.Status
		return err
	})
	if err != nil {
		return domain.Appeal{}, "", err
	}
	slog.InfoContext(ctx, "appeal decided", "driver_id", ap.DriverID, "appeal_id", ap.ID, "state", string(ap.State), "status", string(status))
	return ap, status, nil
}
