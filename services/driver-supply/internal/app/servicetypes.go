package app

import (
	"context"
	"log/slog"
	"time"

	supplyv1 "github.com/h2a26/go/gen/rh/driversupply/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/driverstate"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/internal/svctypes"
	"github.com/h2a26/go/services/driver-supply/internal/domain"
)

// Service types (SVC FSD, ADR-0020, TSD §5.7).

// Reasons of the service-type calls.
const (
	ReasonCannotSwitchOff = "CANNOT_SWITCH_OFF"
	ReasonUnknownTier     = "UNKNOWN_SERVICE_TYPE"
	ReasonUnknownModel    = "UNKNOWN_VEHICLE_MODEL"
)

// ServiceTypes is what the driver app shows (SVC-FR-05).
type ServiceTypes struct {
	Rows []domain.Held
	// CanSwitchOff is SVC-P-10 per type for the driver's city.
	CanSwitchOff map[string]bool
	NextCheckAt  time.Time
}

// types is the service type registry in force.
func (s *Service) types() svctypes.Registry { return s.Types.Get() }

// view is what the app shows for rows in a city.
func (s *Service) view(rows []domain.Held, city string, now time.Time) ServiceTypes {
	rules := s.rules()
	out := ServiceTypes{Rows: rows, CanSwitchOff: map[string]bool{}, NextCheckAt: rules.Weekly.NextRun(now)}
	for _, h := range rows {
		out.CanSwitchOff[h.Tier] = domain.CanSwitchOff(rules.For(city), h.Tier)
	}
	return out
}

// maskChange is an online session whose tier_mask must follow a change.
type maskChange struct {
	sess Session
	mask uint32
	cash bool
}

// assess recomputes a driver's rows for their active vehicle and stores them (SVC-BR-04).
// It publishes ServiceTypesChanged when a held value changed, and returns the open
// session's new mask when it differs (applied to drv:{id} after commit).
func (s *Service) assess(ctx context.Context, tx Tx, d domain.Driver, weekly bool, now time.Time) ([]domain.Held, *maskChange, error) {
	rules := s.rules()
	city := rules.For(d.City)
	today := domain.Today(now)
	vs, err := tx.Vehicles(ctx, d.ID)
	if err != nil {
		return nil, nil, err
	}
	var facts *domain.VehicleFacts
	for _, v := range vs {
		if v.ID == d.ActiveVehicleID && v.State == domain.VehicleActive {
			f, err := s.facts(ctx, tx, v)
			if err != nil {
				return nil, nil, err
			}
			facts = &f
		}
	}
	q, err := tx.Quality(ctx, d.ID)
	if err != nil {
		return nil, nil, err
	}
	prev, err := tx.ServiceTypes(ctx, d.ID)
	if err != nil {
		return nil, nil, err
	}
	rows := domain.Assess(city, s.types(), facts, q, prev, weekly, today, rules.Ref)
	changed, err := tx.PutServiceTypes(ctx, d.ID, rows, now)
	if err != nil {
		return nil, nil, err
	}
	if changed {
		var held []string
		for _, h := range rows {
			if h.Held {
				held = append(held, h.Tier)
			}
		}
		if err := tx.Publish(ctx, Event{d.ID, &supplyv1.ServiceTypesChanged{DriverId: d.ID, Held: held,
			RulesVersion: rules.Ref, AtMs: now.UnixMilli()}}); err != nil {
			return nil, nil, err
		}
	}
	mc, err := s.followMask(ctx, tx, d, rows, vs, now)
	return rows, mc, err
}

// facts reads a vehicle's facts, with its catalog body.
func (s *Service) facts(ctx context.Context, tx Tx, v domain.Vehicle) (domain.VehicleFacts, error) {
	if v.ModelID == "" {
		return v.Facts(nil), nil
	}
	m, ok, err := tx.VehicleModel(ctx, v.ModelID)
	if err != nil || !ok {
		return v.Facts(nil), err
	}
	return v.Facts(&m), nil
}

// followMask: an online driver's mask follows their rows at once (SVC-FR-06, BR-05).
func (s *Service) followMask(ctx context.Context, tx Tx, d domain.Driver, rows []domain.Held, vs []domain.Vehicle, now time.Time) (*maskChange, error) {
	sess, open, err := tx.OpenSession(ctx, d.ID)
	if err != nil || !open {
		return nil, err
	}
	var tiers []string
	for _, v := range vs {
		if v.ID == sess.VehicleID {
			tiers = v.Tiers
		}
	}
	mask := domain.HeldMask(rows, tiers, s.types())
	if mask == sess.TierMask {
		return nil, nil
	}
	if err := tx.SetSessionTierMask(ctx, sess.ID, mask); err != nil {
		return nil, err
	}
	debt, err := tx.Debt(ctx, d.ID)
	if err != nil {
		return nil, err
	}
	cash := d.AcceptCash && debt.CashAllowed
	sess.TierMask = mask
	return &maskChange{sess, mask, cash}, tx.Publish(ctx, Event{d.ID, &supplyv1.DriverAttributesChanged{DriverId: d.ID,
		TierMask: mask, CashOk: cash, AtMs: now.UnixMilli()}})
}

func (s *Service) applyMask(ctx context.Context, mc *maskChange) {
	if mc == nil {
		return
	}
	if _, err := s.State.SetAttrs(ctx, mc.sess.DriverID, driverstate.Attrs{TierMask: &mc.mask}); err != nil {
		slog.WarnContext(ctx, "tier_mask write failed", "driver_id", mc.sess.DriverID, obs.Err(err))
	}
}

// GetServiceTypes returns the driver's rows, brought up to date for car facts.
func (s *Service) GetServiceTypes(ctx context.Context, driverID string) (ServiceTypes, error) {
	now := s.now()
	var rows []domain.Held
	var city string
	var mc *maskChange
	err := s.Store.Tx(ctx, func(tx Tx) error {
		d, err := tx.Driver(ctx, driverID, true)
		if err != nil {
			return err
		}
		city = d.City
		rows, mc, err = s.assess(ctx, tx, d, false, now)
		return err
	})
	if err != nil {
		return ServiceTypes{}, err
	}
	s.applyMask(ctx, mc)
	return s.view(rows, city, now), nil
}

// SetServiceTypeOff records the driver's choice (SVC-FR-06), where SVC-P-10 allows it for
// the type in the driver's city.
func (s *Service) SetServiceTypeOff(ctx context.Context, driverID, tier string, off bool) (ServiceTypes, error) {
	if !s.types().Active(tier) {
		return ServiceTypes{}, apperr.New(apperr.Invalid, ReasonUnknownTier, "unknown service type")
	}
	now := s.now()
	var rows []domain.Held
	var city string
	var mc *maskChange
	err := s.Store.Tx(ctx, func(tx Tx) error {
		d, err := tx.Driver(ctx, driverID, true)
		if err != nil {
			return err
		}
		city = d.City
		if off && !domain.CanSwitchOff(s.rules().For(d.City), tier) {
			return apperr.New(apperr.FailedPrecondition, ReasonCannotSwitchOff, "this service type cannot be switched off here")
		}
		if _, _, err := s.assess(ctx, tx, d, false, now); err != nil { // make sure the rows exist
			return err
		}
		if ok, err := tx.SetSwitchedOff(ctx, driverID, tier, off); err != nil {
			return err
		} else if !ok {
			return apperr.New(apperr.Invalid, ReasonUnknownTier, "service type not offered to this driver")
		}
		rows, mc, err = s.assess(ctx, tx, d, false, now)
		return err
	})
	if err != nil {
		return ServiceTypes{}, err
	}
	s.applyMask(ctx, mc)
	return s.view(rows, city, now), nil
}

// SearchVehicleModels serves the model picker (SVC-FR-04).
func (s *Service) SearchVehicleModels(ctx context.Context, q string, limit int) ([]domain.VehicleModel, error) {
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	if len(q) > 60 {
		return nil, apperr.New(apperr.Invalid, "", "query too long")
	}
	return s.Store.SearchVehicleModels(ctx, q, limit)
}

// WeeklyRunResult counts one weekly re-assessment.
type WeeklyRunResult struct {
	Ran              bool
	Drivers, Changed int
}

// RunServiceTypes is the weekly re-assessment (SVC-BR-05, SVC-P-08), run by one elected
// instance every few minutes: it does nothing until a due time has passed that has no
// run yet. Every ACTIVE driver's vehicles get their car tiers again under the current
// rules, then their rows, now with driver rules.
func (s *Service) RunServiceTypes(ctx context.Context) (WeeklyRunResult, error) {
	now := s.now()
	due := s.rules().Weekly.LastRun(now)
	if ok, err := s.Store.StartRun(ctx, due, now); err != nil || !ok {
		return WeeklyRunResult{}, err
	}
	res := WeeklyRunResult{Ran: true}
	after := ""
	for {
		ids, err := s.Store.ActiveDriversAfter(ctx, after, 500)
		if err != nil {
			return res, err
		}
		if len(ids) == 0 {
			break
		}
		after = ids[len(ids)-1]
		for _, id := range ids {
			changed, err := s.reassess(ctx, id, now)
			if err != nil {
				// One driver must not stop the run; the next run or read retries them.
				slog.ErrorContext(ctx, "service type reassessment failed", "driver_id", id, obs.Err(err))
				continue
			}
			res.Drivers++
			if changed {
				res.Changed++
			}
		}
	}
	slog.InfoContext(ctx, "service types reassessed", "due", due, "drivers", res.Drivers, "changed", res.Changed)
	return res, s.Store.FinishRun(ctx, due, s.now(), res.Drivers, res.Changed)
}

func (s *Service) reassess(ctx context.Context, driverID string, now time.Time) (bool, error) {
	var changed bool
	var mc *maskChange
	err := s.Store.Tx(ctx, func(tx Tx) error {
		d, err := tx.Driver(ctx, driverID, true)
		if err != nil {
			return err
		}
		rules := s.rules()
		vs, err := tx.Vehicles(ctx, d.ID)
		if err != nil {
			return err
		}
		for _, v := range vs {
			f, err := s.facts(ctx, tx, v)
			if err != nil {
				return err
			}
			if err := tx.SetVehicleTiers(ctx, v.ID, domain.CarTiers(rules.For(d.City), s.types(), f, domain.Today(now)), rules.Ref); err != nil {
				return err
			}
		}
		before, err := tx.ServiceTypes(ctx, d.ID)
		if err != nil {
			return err
		}
		rows, m, err := s.assess(ctx, tx, d, true, now)
		changed, mc = heldChanged(before, rows), m
		return err
	})
	if err == nil {
		s.applyMask(ctx, mc)
	}
	return changed, err
}

func heldChanged(before, after []domain.Held) bool {
	was := map[string]bool{}
	for _, h := range before {
		was[h.Tier] = h.Held
	}
	for _, h := range after {
		if was[h.Tier] != h.Held {
			return true
		}
	}
	return false
}
