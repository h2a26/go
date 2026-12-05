package domain

import (
	"errors"
	"time"

	"github.com/h2a26/go/internal/apperr"
)

// Params are the TRP-P parameters a decision uses (FSD Trip Lifecycle §4). A decision
// records the version it used.
type Params struct {
	Version int
	// Ref is the active version's reference (trip@/v3), filled in by the parameter
	// store and never stored in the set's body.
	Ref              string        `json:"-"`
	FreeCancelWindow time.Duration // TRP-P-02
	ETAGrowthFree    time.Duration // TRP-P-03
	WaitingGrace     time.Duration // TRP-P-04
	NoShowWait       time.Duration // TRP-P-05
	SearchLimit      time.Duration // TRP-P-06
	FarePendingMax   time.Duration // TRP-P-08
	ArrivalRadiusM   float64       // TRP-P-01
	// FareWait is how long CompleteTrip waits for the final fare (trip TSD §5.3 step 3).
	FareWait time.Duration
}

// DefaultParams are the FSD defaults, used until the parameter store exists.
func DefaultParams() Params {
	return Params{Version: 0, FreeCancelWindow: 2 * time.Minute, ETAGrowthFree: 5 * time.Minute,
		WaitingGrace: 3 * time.Minute, NoShowWait: 5 * time.Minute, SearchLimit: 3 * time.Minute,
		FarePendingMax: 15 * time.Minute, ArrivalRadiusM: 150, FareWait: 5 * time.Second}
}

// RiderCancel is what the rider-cancel rules need beyond the trip.
type RiderCancel struct {
	Reason string
	// ETAGrowth is the driver's latest pickup ETA minus the ETA shown at assignment;
	// MovedAway is true when the driver drove away from pickup for over 2 minutes.
	// Both are zero when location cannot tell (TRP-BR-04 then cannot apply).
	ETAGrowth time.Duration
	MovedAway bool
	// FeeSen is the cancellation fee for the trip's city and tier (PRC-P-10).
	FeeSen int64
}

// CancelByRider applies TRP-BR-01..04. Retrying after the trip was cancelled returns no change.
func (t *Trip) CancelByRider(c RiderCancel, p Params, now time.Time) (bool, error) {
	if t.State == CancelledByRider {
		return false, nil
	}
	var fee int64
	switch t.State {
	case Searching: // TRP-BR-01
	case DriverAssigned, DriverArrived:
		switch {
		case c.ETAGrowth > p.ETAGrowthFree || c.MovedAway: // TRP-BR-04
			t.flag(FlagDriverETAGrew)
		case now.Sub(t.AssignedAt) <= p.FreeCancelWindow: // TRP-BR-02
		default: // TRP-BR-03
			fee = c.FeeSen
		}
	default:
		return false, illegal(t, "rider cancel")
	}
	t.ParamsVersion = p.Ref
	t.cancelled(CancelledByRider, ActorRider, c.Reason, fee, now)
	return true, nil
}

// DriverCancelResult says what a driver cancel did.
type DriverCancelResult struct {
	Changed bool
	// Redispatch is true when the trip went back to SEARCHING (TRP-BR-07); the driver
	// who left is excluded from the new round.
	Redispatch bool
	LeftDriver string
}

// ReasonNoShow is the CancelTrip reason a driver sends for TRP-BR-06.
const ReasonNoShow = "NO_SHOW"

// CancelByDriver applies TRP-BR-06 (no-show, with fee) and TRP-BR-07 (any other reason:
// back to SEARCHING with priority in a new search round, rider not charged).
func (t *Trip) CancelByDriver(driverID, reason string, feeSen int64, p Params, now time.Time) (DriverCancelResult, error) {
	if t.State == NoShow && t.CancelActor == ActorDriver {
		return DriverCancelResult{}, nil
	}
	if err := t.checkDriver(driverID); err != nil {
		return DriverCancelResult{}, err
	}
	if reason == ReasonNoShow {
		if t.State != DriverArrived {
			return DriverCancelResult{}, illegal(t, "no-show")
		}
		if now.Sub(t.WaitingStartedAt) < p.NoShowWait {
			return DriverCancelResult{}, apperr.New(apperr.FailedPrecondition, ReasonIllegalTransition, "no-show wait has not passed")
		}
		t.ParamsVersion = p.Ref
		t.cancelled(NoShow, ActorDriver, reason, feeSen, now)
		return DriverCancelResult{Changed: true}, nil
	}
	if t.State != DriverAssigned && t.State != DriverArrived {
		return DriverCancelResult{}, illegal(t, "driver cancel")
	}
	left := t.DriverID
	t.DriverID, t.VehicleID, t.AssignedAt, t.WaitingStartedAt = "", "", time.Time{}, time.Time{}
	t.SearchRound++
	t.changed(Searching, now)
	return DriverCancelResult{Changed: true, Redispatch: true, LeftDriver: left}, nil
}

// CancelByOps cancels from any state that allows it (FSD §1); ops and safety cases.
func (t *Trip) CancelByOps(actor, reason string, now time.Time) (bool, error) {
	if t.State == CancelledByOps {
		return false, nil
	}
	switch t.State {
	case Searching, DriverAssigned, OnTrip:
	default:
		return false, illegal(t, "ops cancel")
	}
	t.cancelled(CancelledByOps, actor, reason, 0, now)
	return true, nil
}

func (t *Trip) cancelled(s State, actor, reason string, fee int64, now time.Time) {
	t.CancelActor, t.CancelReason, t.CancelFeeSen = actor, reason, fee
	t.changed(s, now)
}

// Validate refuses a set that would break the trip rules (ADR-0018).
func (p Params) Validate() error {
	if p.ArrivalRadiusM <= 0 || p.SearchLimit <= 0 || p.FarePendingMax <= 0 || p.FareWait <= 0 {
		return errors.New("ArrivalRadiusM, SearchLimit, FarePendingMax and FareWait must be positive")
	}
	return nil
}
