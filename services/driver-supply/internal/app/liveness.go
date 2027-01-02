package app

import (
	"context"
	"errors"
	"log/slog"

	"github.com/google/uuid"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/authn"
	"github.com/h2a26/go/services/driver-supply/internal/domain"
)

// Liveness results.
const (
	LivenessPending = "PENDING"
	LivenessPassed  = "PASSED"
	LivenessFailed  = "FAILED"
)

// StartLiveness opens a vendor session for the app's SDK.
func (s *Service) StartLiveness(ctx context.Context, driverID, purpose, deviceID string) (string, string, error) {
	switch purpose {
	case domain.LivenessPeriodic, domain.LivenessRandom, domain.LivenessNewDevice:
	default:
		return "", "", apperr.New(apperr.Invalid, "", "purpose must be PERIODIC, RANDOM or NEW_DEVICE")
	}
	if purpose == domain.LivenessNewDevice && deviceID == "" {
		return "", "", apperr.New(apperr.Invalid, "", "device_id is required for NEW_DEVICE")
	}
	ref, token, err := s.Vendor.Start(ctx, driverID, purpose)
	if errors.Is(err, ErrVendorDown) {
		return "", "", apperr.Wrap(apperr.Unavailable, "LIVENESS_VENDOR_DOWN", err)
	}
	if err != nil {
		return "", "", err
	}
	l := Liveness{ID: uuid.NewString(), DriverID: driverID, DeviceID: deviceID, Purpose: purpose, VendorRef: ref,
		Result: LivenessPending, At: s.now()}
	err = s.Store.Tx(ctx, func(tx Tx) error {
		if _, err := tx.Driver(ctx, driverID, false); err != nil {
			return err
		}
		return tx.InsertLiveness(ctx, l)
	})
	return l.ID, token, err
}

// CompleteLiveness fetches the vendor's result. A pass records last_liveness_at and, for
// a new device, confirms it with identity (repeated on retry until identity answers). A
// face mismatch suspends the driver (SAF-BR-04) and takes them offline.
func (s *Service) CompleteLiveness(ctx context.Context, sessionID string) (string, error) {
	var l Liveness
	if err := s.Store.Tx(ctx, func(tx Tx) (err error) { l, err = tx.Liveness(ctx, sessionID); return err }); err != nil {
		return "", err
	}
	if c := authn.FromContext(ctx); c != nil && c.Subject != l.DriverID {
		return "", apperr.New(apperr.NotFound, "", "liveness session not found")
	}
	if l.Result == LivenessPending {
		passed, mismatch, score, err := s.Vendor.Result(ctx, l.VendorRef)
		if errors.Is(err, ErrVendorDown) {
			return "", apperr.Wrap(apperr.Unavailable, "LIVENESS_VENDOR_DOWN", err)
		}
		if err != nil {
			return "", err
		}
		now := s.now()
		result := LivenessFailed
		if passed {
			result = LivenessPassed
		}
		suspended := false
		err = s.Store.Tx(ctx, func(tx Tx) error {
			d, err := tx.Driver(ctx, l.DriverID, true)
			if err != nil {
				return err
			}
			if cur, err := tx.Liveness(ctx, l.ID); err != nil || cur.Result != LivenessPending {
				return err // a concurrent completion recorded it
			}
			if err := tx.SetLivenessResult(ctx, l.ID, result, score, now); err != nil {
				return err
			}
			if passed {
				d.LastLivenessAt = now
				return tx.UpdateDriver(ctx, d, now)
			}
			if mismatch && domain.CanSuspend(d.Status) {
				suspended = true
				_, err := s.suspend(ctx, tx, d, ActionRequest{Reason: domain.SuspendSelfieMismatch, Evidence: "LIVENESS",
					Actor: "system"}, now)
				return err
			}
			return nil
		})
		if err != nil {
			return "", err
		}
		l.Result = result
		slog.InfoContext(ctx, "liveness checked", "driver_id", l.DriverID, "purpose", l.Purpose, "result", result, "face_mismatch", mismatch)
		if suspended {
			s.forceOffline(ctx, l.DriverID, domain.OfflineSuspended)
		}
	}
	if l.Result == LivenessPassed && l.Purpose == domain.LivenessNewDevice {
		if err := s.Identity.ConfirmDevice(ctx, l.DriverID, l.DeviceID); err != nil {
			return "", apperr.Wrap(apperr.Unavailable, "", err) // the app retries CompleteLiveness
		}
	}
	return l.Result, nil
}
