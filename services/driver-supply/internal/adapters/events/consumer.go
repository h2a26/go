// Package events handles the Kafka events driver-supply consumes (TSD §4).
package events

import (
	"context"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"

	identityv1 "github.com/h2a26/go/gen/rh/identity/v1"
	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	safetyv1 "github.com/h2a26/go/gen/rh/safety/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/kafkax"
	"github.com/h2a26/go/services/driver-supply/internal/app"
)

// Topics consumed.
const (
	TopicAccounts      = "identity.account.lifecycle.v1"
	TopicTripLifecycle = "trip.trip.lifecycle.v1"
	TopicAccountStatus = "payment.account.status.v1"
	TopicSafety        = "safety.case.lifecycle.v1"
)

func typeOf(m proto.Message) string { return string(m.ProtoReflect().Descriptor().FullName()) }

var (
	accountCreated   = typeOf(&identityv1.AccountCreated{})
	tripCompleted    = typeOf(&tripv1.TripCompleted{})
	tripCancelled    = typeOf(&tripv1.TripCancelled{})
	driverUnassigned = typeOf(&tripv1.DriverUnassigned{})
	debtChanged      = typeOf(&paymentsv1.DriverDebtStatusChanged{})
	riskFlagged      = typeOf(&safetyv1.RiskFlagged{})
)

func decode(r *kgo.Record, m proto.Message) error {
	if err := proto.Unmarshal(r.Value, m); err != nil {
		return apperr.Wrap(apperr.Invalid, "", err) // poison: straight to the DLQ
	}
	return nil
}

// Accounts (group driver-supply-identity) creates a SIGNED_UP profile for each new driver account.
func Accounts(svc *app.Service) kafkax.Handler {
	return func(ctx context.Context, r *kgo.Record) error {
		if kafkax.Header(r, kafkax.HeaderType) != accountCreated {
			return nil
		}
		var e identityv1.AccountCreated
		if err := decode(r, &e); err != nil {
			return err
		}
		if e.GetRole() != "DRIVER" {
			return nil
		}
		return svc.EnsureDriver(ctx, e.GetUserId())
	}
}

// Trips (group driver-supply-session) closes a pending-offline session when the driver's trip ends,
// or goes on without them.
func Trips(svc *app.Service) kafkax.Handler {
	return func(ctx context.Context, r *kgo.Record) error {
		var driverID string
		switch kafkax.Header(r, kafkax.HeaderType) {
		case tripCompleted:
			var e tripv1.TripCompleted
			if err := decode(r, &e); err != nil {
				return err
			}
			driverID = e.GetDriverId()
		case tripCancelled:
			var e tripv1.TripCancelled
			if err := decode(r, &e); err != nil {
				return err
			}
			driverID = e.GetDriverId()
		case driverUnassigned:
			var e tripv1.DriverUnassigned
			if err := decode(r, &e); err != nil {
				return err
			}
			driverID = e.GetDriverId()
		}
		if driverID == "" {
			return nil
		}
		err := svc.TripEnded(ctx, driverID)
		if apperr.KindOf(err) == apperr.NotFound {
			return nil
		}
		return err
	}
}

// Debt (group driver-supply-debt) keeps the local copy of payments' driver debt status.
func Debt(svc *app.Service) kafkax.Handler {
	return func(ctx context.Context, r *kgo.Record) error {
		if kafkax.Header(r, kafkax.HeaderType) != debtChanged {
			return nil
		}
		var e paymentsv1.DriverDebtStatusChanged
		if err := decode(r, &e); err != nil {
			return err
		}
		return svc.DebtChanged(ctx, e.GetDriverId(), app.Debt{CashAllowed: e.GetCashAllowed(), OnlineBlocked: e.GetOnlineBlocked()},
			time.UnixMilli(e.GetAtMs()).UTC())
	}
}

// Safety handles safety.case.lifecycle.v1 for sup-safety: RiskFlagged for drivers and
// devices (TSD §4); the case's other events are not this service's.
func Safety(svc *app.Service) kafkax.Handler {
	return func(ctx context.Context, r *kgo.Record) error {
		if kafkax.Header(r, kafkax.HeaderType) != riskFlagged {
			return nil
		}
		var e safetyv1.RiskFlagged
		if err := decode(r, &e); err != nil {
			return err
		}
		if e.GetSubjectType() != "DRIVER" && e.GetSubjectType() != "DEVICE" {
			return nil
		}
		return svc.RiskFlagged(ctx, app.RiskFlag{ID: e.GetFlagId(), CaseID: e.GetCaseId(), SubjectType: e.GetSubjectType(),
			SubjectID: e.GetSubjectId(), Flag: e.GetFlag(), Action: e.GetAction(), Reason: e.GetReason(), Cleared: e.GetCleared(),
			At: time.UnixMilli(e.GetAtMs()).UTC()})
	}
}
