package app

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
	supplyv1 "github.com/h2a26/go/gen/rh/driversupply/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/driverstate"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/services/driver-supply/internal/domain"
)

// GoOnline is the GoOnline request plus the caller's access-token claims, which carry
// the device attestation (identity TSD §2).
type GoOnline struct {
	DriverID, VehicleID, DeviceID string
	Attestation                   string
	AttestedAt                    time.Time
	DeviceConfirmed               bool // claim dev_ok
}

// Online is GoOnline's answer: a session, or the liveness check needed first.
type Online struct {
	SessionID       string
	LivenessPurpose string
}

const riskDeadline = 100 * time.Millisecond

// GoOnline checks eligibility (TSD §5.2), asks for liveness when due (§5.5), opens a
// session and makes the driver available (§5.3). Retrying is safe: an open session is
// returned again.
func (s *Service) GoOnline(ctx context.Context, r GoOnline) (Online, error) {
	now := s.now()
	var sess Session
	var city string
	var existing bool
	err := s.Store.Tx(ctx, func(tx Tx) error {
		d, err := tx.Driver(ctx, r.DriverID, false)
		if err != nil {
			return err
		}
		city = d.City
		if open, ok, err := tx.OpenSession(ctx, d.ID); err != nil {
			return err
		} else if ok {
			// Asked again. The state store gets what holds now: cash may have been switched
			// off, or stopped by a debt, since the session started.
			debt, err := tx.Debt(ctx, d.ID)
			sess, existing = open, true
			sess.CashOK = d.AcceptCash && debt.CashAllowed
			return err
		}
		p := s.params() // one version decides eligibility and liveness, and the session records it
		e := domain.Eligibility{Driver: d, Attestation: r.Attestation, AttestedAt: r.AttestedAt, Now: now}
		if e.Documents, err = tx.Documents(ctx, d.ID); err != nil {
			return err
		}
		if v, err := vehicleOf(ctx, tx, d.ID, r.VehicleID); err == nil {
			e.Vehicle = &v
		} else if apperr.KindOf(err) != apperr.NotFound {
			return err
		}
		debt, err := tx.Debt(ctx, d.ID)
		if err != nil {
			return err
		}
		e.DebtBlocked = debt.OnlineBlocked
		if e.LocalFlags, err = tx.LocalRiskFlags(ctx, d.ID, r.DeviceID); err != nil {
			return err
		}
		if e.OnlineToday, err = tx.OnlineOn(ctx, d.ID, domain.Today(now), now); err != nil {
			return err
		}
		e.Risk = s.checkRisk(ctx, d.ID, r.DeviceID)
		if reasons := domain.Eligible(e, p); len(reasons) > 0 {
			return apperr.New(apperr.FailedPrecondition, reasons[0], "cannot go online: "+strings.Join(reasons, ", "))
		}
		n, err := tx.SessionsStartedOn(ctx, d.ID, domain.Today(now))
		if err != nil {
			return err
		}
		if purpose := domain.LivenessDue(d, r.DeviceConfirmed, n, now, p, s.LivenessSecret); purpose != "" {
			skip, graced := false, false
			if !s.Vendor.Up(ctx) {
				skip, graced = domain.LivenessOutage(purpose, d, now, p)
				slog.WarnContext(ctx, "liveness vendor down", "driver_id", d.ID, "purpose", purpose, "skipped", skip, "graced", graced)
			}
			if !skip {
				return livenessRequired{purpose}
			}
		}
		// The status check above read without a lock; re-check under the row lock that
		// suspensions take, so a suspension and this session start are serialised.
		if d, err = tx.Driver(ctx, d.ID, true); err != nil {
			return err
		}
		if d.Status != domain.Active {
			return apperr.New(apperr.FailedPrecondition, domain.ReasonNotActive, "cannot go online: "+domain.ReasonNotActive)
		}
		if d.ActiveVehicleID != e.Vehicle.ID { // the car in use is the one service types and expiry follow
			d.ActiveVehicleID = e.Vehicle.ID
			if err := tx.UpdateDriver(ctx, d, now); err != nil {
				return err
			}
		}
		rows, _, err := s.assess(ctx, tx, d, false, now) // no session yet, so no mask to follow
		if err != nil {
			return err
		}
		mask := domain.HeldMask(rows, e.Vehicle.Tiers, s.types())
		if mask == 0 {
			return apperr.New(apperr.FailedPrecondition, domain.ReasonVehicleNotEligible,
				"cannot go online: no service type held with this vehicle")
		}
		sess = Session{ID: uuid.NewString(), DriverID: d.ID, VehicleID: e.Vehicle.ID, DeviceID: r.DeviceID, ParamsVersion: p.Ref,
			TierMask: mask, CashOK: d.AcceptCash && debt.CashAllowed, StartedAt: now}
		var inserted bool
		if sess, inserted, err = tx.InsertSession(ctx, sess); err != nil || !inserted {
			existing = !inserted
			return err
		}
		return tx.Publish(ctx, Event{d.ID, &supplyv1.DriverWentOnline{DriverId: d.ID, SessionId: sess.ID, VehicleId: sess.VehicleID,
			TierMask: sess.TierMask, CashOk: sess.CashOK, City: d.City, AtMs: now.UnixMilli()}})
	})
	var lr livenessRequired
	if errors.As(err, &lr) {
		return Online{LivenessPurpose: lr.purpose}, nil
	}
	if err != nil {
		return Online{}, err
	}
	if existing && sess.VehicleID != r.VehicleID {
		return Online{}, apperr.New(apperr.FailedPrecondition, "ALREADY_ONLINE", "already online with another vehicle; go offline first")
	}
	if err := s.makeAvailable(ctx, sess); err != nil {
		return Online{}, err
	}
	if !existing {
		slog.InfoContext(ctx, "driver online", "driver_id", sess.DriverID, "session_id", sess.ID, "vehicle_id", sess.VehicleID,
			"tiers", strings.Join(s.types().Names(sess.TierMask), ","), obs.City(city))
	}
	return Online{SessionID: sess.ID}, nil
}

type livenessRequired struct{ purpose string }

func (l livenessRequired) Error() string { return "liveness required: " + l.purpose }

func (s *Service) checkRisk(ctx context.Context, driverID, deviceID string) domain.Risk {
	ctx, cancel := context.WithTimeout(ctx, riskDeadline)
	defer cancel()
	allow, err := s.Risk.CheckGoOnline(ctx, driverID, deviceID)
	switch {
	case err != nil:
		slog.WarnContext(ctx, "risk check unavailable; local flags decide", "driver_id", driverID, obs.Err(err))
		return domain.RiskUnavailable
	case !allow:
		return domain.RiskDeny
	}
	return domain.RiskAllow
}

// makeAvailable writes offline → available with the session's attributes, then re-reads
// the session: if a forced offline closed it meanwhile, it takes the driver offline again
// (TSD §5.3). A failure after retries is left to the location state reconciler (§6).
func (s *Service) makeAvailable(ctx context.Context, sess Session) error {
	no := false
	attrs := driverstate.Attrs{TierMask: &sess.TierMask, CashOK: &sess.CashOK, PendingOffline: &no}
	var res driverstate.Result
	var err error
	for range 3 {
		res, err = s.State.CAS(ctx, sess.DriverID, driverstate.CAS{
			From: []driverstate.State{driverstate.Offline, driverstate.Unknown}, To: driverstate.Available,
			CreateTTL: s.params().NoSignal, Attrs: attrs})
		if err == nil {
			break
		}
	}
	if err != nil {
		slog.ErrorContext(ctx, "driver state write failed; reconciler will restore it", "driver_id", sess.DriverID, obs.Err(err))
		return nil
	}
	if !res.OK && res.State != driverstate.Missing {
		// Already available or busy (a retried GoOnline): keep the state, refresh the attributes.
		if _, err := s.State.SetAttrs(ctx, sess.DriverID, driverstate.Attrs{TierMask: &sess.TierMask, CashOK: &sess.CashOK}); err != nil {
			slog.WarnContext(ctx, "driver attributes write failed", "driver_id", sess.DriverID, obs.Err(err))
		}
	}
	var open bool
	if err := s.Store.Tx(ctx, func(tx Tx) error {
		cur, ok, err := tx.OpenSession(ctx, sess.DriverID)
		open = ok && cur.ID == sess.ID
		return err
	}); err != nil {
		return err
	}
	if !open {
		if _, err := s.State.CAS(ctx, sess.DriverID, driverstate.CAS{From: []driverstate.State{driverstate.Available}, To: driverstate.Offline}); err != nil {
			slog.ErrorContext(ctx, "could not undo available after a forced offline", "driver_id", sess.DriverID, obs.Err(err))
		}
		return apperr.New(apperr.FailedPrecondition, domain.ReasonNotActive, "went offline while going online")
	}
	return nil
}

// Offline status values.
const (
	StatusOffline = "OFFLINE"
	StatusPending = "PENDING"
)

// GoOffline takes the driver offline now, or when the current offer or trip ends.
func (s *Service) GoOffline(ctx context.Context, driverID, reason string) (string, error) {
	var sess Session
	var open bool
	if err := s.Store.Tx(ctx, func(tx Tx) error {
		if _, err := tx.Driver(ctx, driverID, false); err != nil {
			return err
		}
		var err error
		sess, open, err = tx.OpenSession(ctx, driverID)
		return err
	}); err != nil {
		return "", err
	}
	if !open {
		// Nothing to close; make sure no stale state keeps the driver matchable.
		if _, err := s.State.CAS(ctx, driverID, driverstate.CAS{From: []driverstate.State{driverstate.Available}, To: driverstate.Offline}); err != nil {
			return "", err
		}
		return StatusOffline, nil
	}
	return s.offline(ctx, sess, reason)
}

// offline is GoOffline for an open session, also used by forced offline and the sweeper.
//
// Order matters against a concurrent GoOnline (TSD §11): the session is closed in
// Postgres before drv:{id} is set offline. GoOnline writes available and then re-reads
// its session, so whichever of the two writes lands last, the driver ends offline: either
// this CAS overwrites available, or GoOnline's re-read sees the closed session and undoes it.
func (s *Service) offline(ctx context.Context, sess Session, reason string) (string, error) {
	snap, err := s.State.Get(ctx, sess.DriverID)
	if err != nil {
		return "", err
	}
	yes := true
	if snap.State.Busy() && reason == domain.OfflineDriver {
		// Offered or on a trip: dispatch or location completes the move to offline when the
		// offer or trip ends (they honour pending_offline); the session closes then.
		if _, err := s.State.SetAttrs(ctx, sess.DriverID, driverstate.Attrs{PendingOffline: &yes}); err != nil {
			return "", err
		}
		if err := s.Store.Tx(ctx, func(tx Tx) error { return tx.SetPendingOffline(ctx, sess.ID, true) }); err != nil {
			return "", err
		}
		// The offer may have been released between the read and set_attrs, landing the
		// driver in available with the flag set: one CAS catches that.
		if res, err := s.State.CAS(ctx, sess.DriverID, driverstate.CAS{From: []driverstate.State{driverstate.Available}, To: driverstate.Offline}); err == nil && res.OK {
			return StatusOffline, s.closeSession(ctx, sess, reason)
		}
		slog.InfoContext(ctx, "offline pending until the trip ends", "driver_id", sess.DriverID, "state", string(snap.State))
		return StatusPending, nil
	}
	if err := s.closeSession(ctx, sess, reason); err != nil {
		return "", err
	}
	res, err := s.State.CAS(ctx, sess.DriverID, driverstate.CAS{
		From: []driverstate.State{driverstate.Available, driverstate.Unknown, driverstate.Offline}, To: driverstate.Offline})
	if err != nil {
		return "", err
	}
	if !res.OK && res.State.Busy() {
		// A forced offline while busy: the trip finishes (DRV-BR-02, DRV-BR-09) and its end
		// lands offline instead of available.
		if _, err := s.State.SetAttrs(ctx, sess.DriverID, driverstate.Attrs{PendingOffline: &yes}); err != nil {
			return "", err
		}
		if res, err := s.State.CAS(ctx, sess.DriverID, driverstate.CAS{From: []driverstate.State{driverstate.Available}, To: driverstate.Offline}); err != nil || !res.OK {
			slog.InfoContext(ctx, "forced offline after the current trip", "driver_id", sess.DriverID, "state", string(res.State))
		}
	}
	return StatusOffline, nil
}

func (s *Service) closeSession(ctx context.Context, sess Session, reason string) error {
	now := s.now()
	var closed bool
	err := s.Store.Tx(ctx, func(tx Tx) error {
		var err error
		if closed, err = tx.EndSession(ctx, sess.ID, reason, now); err != nil || !closed {
			return err
		}
		events := []Event{{sess.DriverID, &supplyv1.DriverWentOffline{DriverId: sess.DriverID, SessionId: sess.ID,
			Reason: reason, AtMs: now.UnixMilli()}}}
		if told := domain.ShiftEndReason(reason); told != "" {
			events = append(events, shiftEnded(ctx, sess.DriverID, told, now))
		}
		return tx.Publish(ctx, events...)
	})
	if closed {
		slog.InfoContext(ctx, "driver offline", "driver_id", sess.DriverID, "session_id", sess.ID, "reason", reason,
			obs.Duration("online", now.Sub(sess.StartedAt)))
	}
	return err
}

// shiftEnded tells the driver's app why the server took them offline (DRV-BR-19).
func shiftEnded(ctx context.Context, driverID, reason string, now time.Time) Event {
	payload, _ := proto.Marshal(&devicev1.ShiftEnded{Reason: reason, AtMs: now.UnixMilli()})
	id, _ := uuid.NewV7()
	return Event{driverID, &devicev1.OutboundMessage{UserId: driverID, MustSee: true, CollapseKey: "shift",
		Envelope: &devicev1.DeviceEnvelope{MsgId: id.String(), Type: "ShiftEnded", ServerTimeMs: now.UnixMilli(),
			ExpiresAtMs: now.Add(10 * time.Minute).UnixMilli(), RequiresAck: true, Payload: payload, Traceparent: obs.Traceparent(ctx)}}}
}

// forceOffline takes a driver offline after a status change; an active trip finishes
// (DRV-BR-02, DRV-BR-09). Failures are logged: the sweeper and the eligibility check
// at the next GoOnline catch what is missed.
func (s *Service) forceOffline(ctx context.Context, driverID, reason string) {
	var sess Session
	var open bool
	if err := s.Store.Tx(ctx, func(tx Tx) (err error) {
		sess, open, err = tx.OpenSession(ctx, driverID)
		return err
	}); err != nil || !open {
		if err != nil {
			slog.ErrorContext(ctx, "forced offline failed", "driver_id", driverID, obs.Err(err))
		}
		return
	}
	if _, err := s.offline(ctx, sess, reason); err != nil {
		slog.ErrorContext(ctx, "forced offline failed", "driver_id", driverID, "reason", reason, obs.Err(err))
	}
}

// OnlineStatus is GetOnlineStatus's answer, for the location state reconciler.
type OnlineStatus struct {
	Online  bool
	Session Session
}

// GetOnlineStatus reports the open session, if any.
func (s *Service) GetOnlineStatus(ctx context.Context, driverID string) (OnlineStatus, error) {
	var st OnlineStatus
	err := s.Store.Tx(ctx, func(tx Tx) error {
		d, err := tx.Driver(ctx, driverID, false)
		if err != nil {
			return err
		}
		if st.Session, st.Online, err = tx.OpenSession(ctx, driverID); err != nil || !st.Online {
			return err
		}
		debt, err := tx.Debt(ctx, driverID)
		st.Session.CashOK = d.AcceptCash && debt.CashAllowed // current, not as at session start
		return err
	})
	return st, err
}

// SetPreferences records accept_cash; an online driver's cash_ok follows at once.
func (s *Service) SetPreferences(ctx context.Context, driverID string, acceptCash bool) error {
	now := s.now()
	var sess Session
	var open bool
	var cashOK bool
	err := s.Store.Tx(ctx, func(tx Tx) error {
		d, err := tx.Driver(ctx, driverID, true)
		if err != nil {
			return err
		}
		d.AcceptCash = acceptCash
		if err := tx.UpdateDriver(ctx, d, now); err != nil {
			return err
		}
		if sess, open, err = tx.OpenSession(ctx, driverID); err != nil || !open {
			return err
		}
		debt, err := tx.Debt(ctx, driverID)
		if err != nil {
			return err
		}
		cashOK = acceptCash && debt.CashAllowed
		return tx.Publish(ctx, Event{driverID, &supplyv1.DriverAttributesChanged{DriverId: driverID, TierMask: sess.TierMask,
			CashOk: cashOK, AtMs: now.UnixMilli()}})
	})
	if err == nil && open {
		if _, err := s.State.SetAttrs(ctx, driverID, driverstate.Attrs{CashOK: &cashOK}); err != nil {
			slog.WarnContext(ctx, "cash_ok write failed", "driver_id", driverID, obs.Err(err))
		}
	}
	return err
}

// DebtChanged applies payments' DriverDebtStatusChanged (PAY-BR-09): cash trips follow
// cash_allowed at once for an online driver (DSP-BR-08); online_blocked stops the next
// go-online (DRV-BR-01) without ending the current session.
func (s *Service) DebtChanged(ctx context.Context, driverID string, debt Debt, at time.Time) error {
	now := s.now()
	var open bool
	var cashOK bool
	err := s.Store.Tx(ctx, func(tx Tx) error {
		if err := tx.SetDebt(ctx, driverID, debt, at); err != nil {
			return err
		}
		d, err := tx.Driver(ctx, driverID, false)
		if apperr.KindOf(err) == apperr.NotFound {
			return nil // payments may know a driver before this service does
		}
		if err != nil {
			return err
		}
		sess, isOpen, err := tx.OpenSession(ctx, driverID)
		if err != nil || !isOpen {
			return err
		}
		current, err := tx.Debt(ctx, driverID) // a newer status may already be stored
		if err != nil {
			return err
		}
		open, cashOK = true, d.AcceptCash && current.CashAllowed
		return tx.Publish(ctx, Event{driverID, &supplyv1.DriverAttributesChanged{DriverId: driverID, TierMask: sess.TierMask,
			CashOk: cashOK, AtMs: now.UnixMilli()}})
	})
	if err == nil && open {
		if _, err := s.State.SetAttrs(ctx, driverID, driverstate.Attrs{CashOK: &cashOK}); err != nil {
			slog.WarnContext(ctx, "cash_ok write failed", "driver_id", driverID, obs.Err(err))
		}
	}
	if err == nil {
		slog.InfoContext(ctx, "driver debt status applied", obs.DriverID(driverID), "cash_allowed", debt.CashAllowed,
			"online_blocked", debt.OnlineBlocked)
	}
	return err
}
