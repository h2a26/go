package app

import (
	"context"
	"log/slog"
	"slices"

	supplyv1 "github.com/h2a26/go/gen/rh/driversupply/v1"
	"github.com/h2a26/go/internal/driverstate"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/services/driver-supply/internal/domain"
)

// SweepResult counts what one sweep closed.
type SweepResult struct{ Checked, NoSignal, Closed int }

// Sweep is the no-signal sweeper (TSD §5.3), run by one elected instance every 60 s:
// an available driver with no ping for DRV no-signal time goes offline; a session whose
// driver is already offline (a pending offline completed by dispatch or location, or a
// reconciler correction) or has no state at all is closed.
func (s *Service) Sweep(ctx context.Context) (SweepResult, error) {
	sessions, err := s.Store.OpenSessions(ctx)
	if err != nil || len(sessions) == 0 {
		return SweepResult{}, err
	}
	var res SweepResult
	now := s.now()
	const batch = 500
	for i := 0; i < len(sessions); i += batch {
		part := sessions[i:min(i+batch, len(sessions))]
		ids := make([]string, len(part))
		for j, ss := range part {
			ids[j] = ss.DriverID
		}
		snaps, err := s.State.GetMany(ctx, ids)
		if err != nil {
			return res, err
		}
		for j, snap := range snaps {
			sess := part[j]
			res.Checked++
			last := snap.LastPing
			if last.IsZero() {
				last = sess.StartedAt // online but no ping yet
			}
			switch {
			case snap.State == driverstate.Missing && now.Sub(sess.StartedAt) > s.params().NoSignal:
				res.Closed++
				s.closeLogged(ctx, sess, domain.OfflineNoSignal)
			case snap.State == driverstate.Offline:
				reason := domain.OfflineReconciled
				if sess.PendingOffline || snap.PendingOffline {
					reason = domain.OfflinePending
				}
				res.Closed++
				s.closeLogged(ctx, sess, reason)
			case snap.State == driverstate.Available && now.Sub(last) > s.params().NoSignal:
				r, err := s.State.CAS(ctx, sess.DriverID, driverstate.CAS{From: []driverstate.State{driverstate.Available},
					To: driverstate.Offline, Ver: snap.Ver})
				if err != nil || !r.OK {
					continue // it changed meanwhile: next sweep
				}
				res.NoSignal++
				s.closeLogged(ctx, sess, domain.OfflineNoSignal)
			}
		}
	}
	if res.NoSignal+res.Closed > 0 {
		slog.InfoContext(ctx, "sweep closed sessions", "checked", res.Checked, "no_signal", res.NoSignal, "closed", res.Closed)
	}
	return res, nil
}

func (s *Service) closeLogged(ctx context.Context, sess Session, reason string) {
	if err := s.closeSession(ctx, sess, reason); err != nil {
		slog.ErrorContext(ctx, "close session failed", "driver_id", sess.DriverID, "session_id", sess.ID, obs.Err(err))
	}
}

// TripEnded handles TripCompleted, TripCancelled and DriverUnassigned for a driver: a pending offline
// whose state location already moved to offline closes now; otherwise the sweeper
// closes it when it does.
func (s *Service) TripEnded(ctx context.Context, driverID string) error {
	var sess Session
	var open bool
	if err := s.Store.Tx(ctx, func(tx Tx) (err error) { sess, open, err = tx.OpenSession(ctx, driverID); return err }); err != nil {
		return err
	}
	if !open || !sess.PendingOffline {
		return nil
	}
	snap, err := s.State.Get(ctx, driverID)
	if err != nil {
		return err
	}
	if snap.State == driverstate.Offline || snap.State == driverstate.Missing {
		return s.closeSession(ctx, sess, domain.OfflinePending)
	}
	return nil
}

// ExpiryResult counts one run of the expiry job.
type ExpiryResult struct{ Reminded, Expired, Suspended int }

// ExpireDocuments is the daily document job (TSD §5.4, DRV-BR-02): reminders 30, 7 and 1
// days ahead, once each; documents on or past their expiry date become EXPIRED, their
// vehicle goes back to PENDING, and a driver whose own or active-vehicle document expired
// is suspended (DOCUMENT_EXPIRED) and taken offline, finishing any trip. With another
// approved car, that one becomes the active car and the driver is only taken offline
// (DRV-BR-02). Safe to rerun.
func (s *Service) ExpireDocuments(ctx context.Context) (ExpiryResult, error) {
	now := s.now()
	today := domain.Today(now)
	var res ExpiryResult
	for _, days := range s.params().ExpiryReminders {
		docs, err := s.Store.DocumentsExpiringOn(ctx, today.AddDays(days))
		if err != nil {
			return res, err
		}
		for _, d := range docs {
			err := s.Store.Tx(ctx, func(tx Tx) error {
				first, err := tx.RemindOnce(ctx, d.ID, days)
				if err != nil || !first {
					return err
				}
				res.Reminded++
				return tx.Publish(ctx, Event{d.DriverID, &supplyv1.DocumentExpiring{DriverId: d.DriverID, DocumentId: d.ID,
					Kind: string(d.Kind), ExpiresOn: d.ExpiresOn.String(), DaysLeft: int32(days)}})
			})
			if err != nil {
				return res, err
			}
		}
	}
	expired, err := s.Store.DocumentsExpiredBy(ctx, today)
	if err != nil {
		return res, err
	}
	offline := map[string]bool{}
	for _, doc := range expired {
		suspended, switched := false, false
		err := s.Store.Tx(ctx, func(tx Tx) error {
			suspended, switched = false, false
			d, err := tx.Driver(ctx, doc.DriverID, true)
			if err != nil {
				return err
			}
			cur, err := tx.Document(ctx, doc.ID)
			if err != nil || cur.State != domain.DocApproved {
				return err
			}
			if err := tx.SetDocumentState(ctx, doc.ID, domain.DocExpired, "", "system"); err != nil {
				return err
			}
			if err := tx.Publish(ctx, Event{d.ID, &supplyv1.DocumentExpired{DriverId: d.ID, DocumentId: doc.ID,
				Kind: string(doc.Kind), ExpiresOn: doc.ExpiresOn.String()}}); err != nil {
				return err
			}
			if doc.VehicleID != "" {
				vs, err := tx.Vehicles(ctx, d.ID)
				if err != nil {
					return err
				}
				if i := slices.IndexFunc(vs, func(v domain.Vehicle) bool { return v.ID == doc.VehicleID }); i >= 0 &&
					vs[i].State == domain.VehicleActive { // a car taken out of use stays out of use
					vs[i].State = domain.VehiclePending
					if err := tx.SetVehicleState(ctx, doc.VehicleID, domain.VehiclePending); err != nil {
						return err
					}
				}
				if doc.VehicleID != d.ActiveVehicleID {
					return nil
				}
				if i := slices.IndexFunc(vs, func(v domain.Vehicle) bool { return v.State == domain.VehicleActive }); i >= 0 {
					switched, d.ActiveVehicleID = true, vs[i].ID
					return tx.UpdateDriver(ctx, d, now)
				}
			}
			if !domain.CanSuspend(d.Status) {
				return nil
			}
			acts, err := tx.Actions(ctx, d.ID)
			if err != nil {
				return err
			}
			for _, a := range domain.OpenSuspensions(acts) {
				if a.Reason == domain.SuspendDocumentExpired {
					return nil // one open expiry suspension per driver
				}
			}
			suspended = true
			_, err = s.suspend(ctx, tx, d, ActionRequest{Reason: domain.SuspendDocumentExpired, Evidence: "DOCUMENT",
				Actor: "system"}, now)
			return err
		})
		if err != nil {
			return res, err
		}
		res.Expired++
		if suspended {
			res.Suspended++
		}
		if suspended || switched {
			offline[doc.DriverID] = true
		}
	}
	for id := range offline {
		s.forceOffline(ctx, id, domain.OfflineDocument)
	}
	if res.Reminded+res.Expired > 0 {
		slog.InfoContext(ctx, "document expiry run", "day", today.String(), "reminded", res.Reminded, "expired", res.Expired,
			"suspended", res.Suspended)
	}
	return res, nil
}
