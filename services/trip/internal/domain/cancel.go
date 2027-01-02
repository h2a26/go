package domain

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/h2a26/go/internal/apperr"
)

// Params are the TRP-P parameters a decision uses (FSD Trip Lifecycle §4). A trip keeps the
// version it was booked with, and a decision records the version it used.
type Params struct {
	Version int
	// Ref is the active version's reference (trip@/v3), filled in by the parameter
	// store and never stored in the set's body.
	Ref              string        `json:"-"`
	FreeCancelWindow time.Duration // TRP-P-02
	ETAGrowthFree    time.Duration // TRP-P-03
	WaitingGrace     time.Duration // TRP-P-04
	NoShowWait       time.Duration // TRP-P-05
	// WaitingRules are exceptions to these two times. The first that fits a trip counts.
	WaitingRules []WaitingRule
	// SearchLimit is TRP-P-06. Dispatch ends a search at its own SearchTimeout; trip ends one
	// dispatch never answered at twice this. Change the two sets together.
	SearchLimit    time.Duration
	FarePendingMax time.Duration // TRP-P-08
	ArrivalRadiusM float64       // TRP-P-01
	// A rider with more than DriverAskedClaims cancels for DRIVER_ASKED in DriverAskedWindow is
	// flagged (TRP-P-09).
	DriverAskedClaims int
	DriverAskedWindow time.Duration
	// FareWait is how long CompleteTrip waits for the final fare (trip TSD §5.3 step 3).
	FareWait time.Duration
}

// DefaultParams are the FSD defaults, used until the parameter store exists.
func DefaultParams() Params {
	return Params{Version: 0, FreeCancelWindow: 2 * time.Minute, ETAGrowthFree: 5 * time.Minute,
		WaitingGrace: 3 * time.Minute, NoShowWait: 5 * time.Minute, WaitingRules: []WaitingRule{}, SearchLimit: 3 * time.Minute,
		FarePendingMax: 15 * time.Minute, ArrivalRadiusM: 150, DriverAskedClaims: 3, DriverAskedWindow: 30 * 24 * time.Hour,
		FareWait: 5 * time.Second}
}

// WaitingRule sets other waiting times for a city, a service type or pickup zones (maps zone IDs
// like KUL-KLIA; any of them). What it leaves empty fits every trip.
type WaitingRule struct {
	City, Tier string
	Zones      []string
	Grace      time.Duration
	NoShow     time.Duration
}

func (r WaitingRule) fits(q Quote) bool {
	return (r.City == "" || r.City == q.City) && (r.Tier == "" || r.Tier == q.Tier) &&
		(len(r.Zones) == 0 || slices.ContainsFunc(r.Zones, func(z string) bool { return slices.Contains(q.PickupZones, z) }))
}

// WaitingTimes are, for a trip booked with q, how long waiting at the pickup is free and after how
// long the driver may leave.
func (p Params) WaitingTimes(q Quote) (grace, noShow time.Duration) {
	for _, r := range p.WaitingRules {
		if r.fits(q) {
			return r.Grace, r.NoShow
		}
	}
	return p.WaitingGrace, p.NoShowWait
}

// RiderCancel is what the rider-cancel rules need beyond the trip.
type RiderCancel struct {
	Reason string
	// Arriving is when a driver on the way will be at the pickup, and DroveAway that they have
	// been driving away from it for 2 minutes. Both are zero when location and maps cannot tell;
	// then only the clock says who is late (TRP-BR-04).
	Arriving  time.Time
	DroveAway bool
	// EarlierClaims is how often this rider has cancelled for DRIVER_ASKED in the window of TRP-P-09.
	EarlierClaims int
	// FeeSen is the cancellation fee for the trip's city and tier (PRC-P-10).
	FeeSen int64
	// ShownFeeSen is the fee the rider saw; nil when the app did not say.
	ShownFeeSen *int64
}

// ReasonDriverAsked is the CancelTrip reason a rider sends for TRP-BR-12.
const ReasonDriverAsked = "DRIVER_ASKED"

// LateBy is how far the driver is behind the arrival promised at assignment, negative when they
// are early: at the pickup by when they came, on the way by arriving (zero: not known), and at
// least by now. 0 when nothing was promised.
func (t *Trip) LateBy(arriving, now time.Time) time.Duration {
	if t.PickupETAS == 0 || t.AssignedAt.IsZero() {
		return 0
	}
	there := now
	if t.State == DriverArrived {
		there = t.WaitingStartedAt
	} else if arriving.After(now) {
		there = arriving
	}
	return there.Sub(t.AssignedAt.Add(time.Duration(t.PickupETAS) * time.Second))
}

// riderFee is what a cancel costs the rider now, and the review flags it earns
// (TRP-BR-01..04 and 12).
func (t *Trip) riderFee(c RiderCancel, p Params, now time.Time) (int64, []string, error) {
	switch t.State {
	case Searching: // TRP-BR-01
		return 0, nil, nil
	case DriverAssigned, DriverArrived:
	default:
		return 0, nil, illegal(t, "rider cancel")
	}
	switch {
	case c.Reason == ReasonDriverAsked: // TRP-BR-12
		if c.EarlierClaims >= p.DriverAskedClaims {
			return 0, []string{FlagDriverAsked, FlagRiderClaims}, nil
		}
		return 0, []string{FlagDriverAsked}, nil
	case now.Sub(t.AssignedAt) <= p.FreeCancelWindow: // TRP-BR-02
		return 0, nil, nil
	case t.State == DriverAssigned && c.DroveAway, t.LateBy(c.Arriving, now) > p.ETAGrowthFree: // TRP-BR-04
		return 0, []string{FlagDriverETAGrew}, nil
	}
	return c.FeeSen, nil, nil // TRP-BR-03
}

// CancelByRider applies TRP-BR-01..04 and 12, and charges no more than the rider was shown
// (trip TSD §5.4). Retrying after the trip was cancelled returns no change.
func (t *Trip) CancelByRider(c RiderCancel, p Params, now time.Time) (bool, error) {
	if t.State == CancelledByRider {
		return false, nil
	}
	fee, flags, err := t.riderFee(c, p, now)
	if err != nil {
		return false, err
	}
	if c.ShownFeeSen != nil && fee > *c.ShownFeeSen {
		return false, apperr.New(apperr.FailedPrecondition, ReasonCancelFeeChanged, "the fee is higher than the one shown")
	}
	for _, f := range flags {
		t.flag(f)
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
		if _, noShow := p.WaitingTimes(t.Quote); now.Sub(t.WaitingStartedAt) < noShow {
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
	t.DriverID, t.VehicleID, t.AssignedAt, t.PickupETAS, t.WaitingStartedAt = "", "", time.Time{}, 0, time.Time{}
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
	case Searching, DriverAssigned, DriverArrived, OnTrip:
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
	if p.DriverAskedClaims < 0 || p.DriverAskedWindow < 0 {
		return errors.New("DriverAskedClaims and DriverAskedWindow must not be negative")
	}
	if err := errors.Join(minutes("FreeCancelWindow", p.FreeCancelWindow), minutes("ETAGrowthFree", p.ETAGrowthFree),
		waiting("", p.WaitingGrace, p.NoShowWait)); err != nil {
		return err
	}
	for i, r := range p.WaitingRules {
		at := fmt.Sprintf("WaitingRules[%d]: ", i)
		if r.City == "" && r.Tier == "" && len(r.Zones) == 0 {
			return errors.New(at + "name a City, a Tier or Zones; for every trip change WaitingGrace and NoShowWait")
		}
		if err := waiting(at, r.Grace, r.NoShow); err != nil {
			return err
		}
	}
	return nil
}

// waiting refuses times that contradict each other: a driver who may leave while the rider still
// waits for free.
func waiting(at string, grace, noShow time.Duration) error {
	if err := errors.Join(minutes(at+"free waiting", grace), minutes(at+"no-show time", noShow)); err != nil {
		return err
	}
	if noShow == 0 {
		return errors.New(at + "the no-show time must be more than 0")
	}
	if noShow < grace {
		return fmt.Errorf("%sthe no-show time (%v) must not be before the free waiting ends (%v)", at, noShow, grace)
	}
	return nil
}

// minutes refuses a time nobody can mean: a plain 3 is 3 nanoseconds, so "3m" has to be written.
func minutes(name string, d time.Duration) error {
	if d < 0 || d > time.Hour || d%time.Second != 0 {
		return fmt.Errorf("%s must be between 0 and 1 hour in whole seconds, written like \"3m\" (got %v)", name, d)
	}
	return nil
}
