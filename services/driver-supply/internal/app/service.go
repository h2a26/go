package app

import (
	"context"
	"github.com/h2a26/go/internal/params"
	"github.com/h2a26/go/internal/svctypes"
	"time"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/clock"
	"github.com/h2a26/go/services/driver-supply/internal/domain"
)

// Topic is supply.driver.status.v1.
const Topic = "supply.driver.status.v1"

// TopicDevice is what push-router takes to the phones (gateway TSD §4).
const TopicDevice = "device.outbound.v1"

// Deps are the service's collaborators.
type Deps struct {
	Store    Store
	State    DriverState
	Risk     Risk
	Vendor   LivenessVendor
	Objects  ObjectStore
	Identity Identity
	Crypto   Crypto
	Clock    clock.Clock
	Params   domain.Params
	// ParamSet, when set, is the parameter store (ADR-0018); Params is then unused.
	ParamSet *params.Set[domain.Params]
	// LivenessSecret keys the random liveness draw (TSD §5.5).
	LivenessSecret []byte
	// Rules are the service-type rules (SVC); RuleSet, when set, is the parameter store's.
	Rules   domain.ServiceRules
	RuleSet *params.Set[domain.ServiceRules]
	// Types is the service type registry, read from pricing (ADR-0020 r2); nil means the
	// launch registry.
	Types *svctypes.Reader
}

// Service implements the use cases.
type Service struct{ Deps }

// New returns the service.
func New(d Deps) *Service {
	if d.Clock == nil {
		d.Clock = clock.System{}
	}
	return &Service{d}
}

func (s *Service) now() time.Time { return s.Clock.Now() }

func illegal(msg string) error {
	return apperr.New(apperr.FailedPrecondition, domain.ReasonIllegalStatus, msg)
}

// DriverView is a driver with what the app shows: the actions in force, their appeals by
// action ID, and documents.
type DriverView struct {
	Driver    domain.Driver
	Open      []domain.Action
	Appeals   map[string]domain.Appeal
	Documents []domain.Document
}

// GetDriver reads a driver.
func (s *Service) GetDriver(ctx context.Context, id string) (DriverView, error) {
	var v DriverView
	err := s.Store.Tx(ctx, func(tx Tx) (err error) {
		v, err = view(ctx, tx, id, false)
		return err
	})
	return v, err
}

func view(ctx context.Context, tx Tx, id string, lock bool) (DriverView, error) {
	d, err := tx.Driver(ctx, id, lock)
	if err != nil {
		return DriverView{}, err
	}
	acts, err := tx.Actions(ctx, id)
	if err != nil {
		return DriverView{}, err
	}
	appeals, err := tx.Appeals(ctx, id)
	if err != nil {
		return DriverView{}, err
	}
	docs, err := tx.Documents(ctx, id)
	return DriverView{Driver: d, Open: domain.Standing(acts), Appeals: appeals, Documents: docs}, err
}

// Card is what a rider may see about the assigned driver (SAF-FR-01).
type Card struct {
	DisplayName string
	Vehicle     domain.Vehicle
	Model       *domain.VehicleModel // nil when the vehicle has no catalog model
}

// GetDriverCard returns the driver's name and the vehicle of the open session (or the
// active vehicle).
func (s *Service) GetDriverCard(ctx context.Context, id string) (Card, error) {
	var c Card
	err := s.Store.Tx(ctx, func(tx Tx) error {
		d, err := tx.Driver(ctx, id, false)
		if err != nil {
			return err
		}
		c.DisplayName = d.DisplayName
		vid := d.ActiveVehicleID
		if sess, ok, err := tx.OpenSession(ctx, id); err != nil {
			return err
		} else if ok {
			vid = sess.VehicleID
		}
		vs, err := tx.Vehicles(ctx, id)
		if err != nil {
			return err
		}
		for _, v := range vs {
			if v.ID == vid {
				c.Vehicle = v
			}
		}
		if c.Vehicle.ModelID != "" {
			m, ok, err := tx.VehicleModel(ctx, c.Vehicle.ModelID)
			if ok {
				c.Model = &m
			}
			return err
		}
		return nil
	})
	return c, err
}

// rules are the active service type rules (ADR-0021), read like params.
func (s *Service) rules() domain.ServiceRules {
	if s.RuleSet != nil {
		return s.RuleSet.Value()
	}
	if s.Rules.Cities == nil {
		return domain.DefaultServiceRules()
	}
	return s.Rules
}

// params is the active parameter set: the store's when there is one, else Params. Read
// it once per decision so the decision and the version it records agree.
func (s *Service) params() domain.Params {
	if s.ParamSet != nil {
		return s.ParamSet.Value()
	}
	return s.Params
}
