// Package events handles the Kafka events trip consumes (trip TSD §4).
package events

import (
	"context"

	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"

	dispatchv1 "github.com/h2a26/go/gen/rh/dispatch/v1"
	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/kafkax"
	"github.com/h2a26/go/services/trip/internal/app"
)

// Topics trip consumes.
const (
	// TopicOfferLifecycle carries dispatch's offer and search outcomes.
	TopicOfferLifecycle = "dispatch.offer.lifecycle.v1"
	// TopicLifecycle is trip's own lifecycle, read back for the fare finaliser.
	TopicLifecycle = app.TopicLifecycle
	// TopicAccountStatus carries payments' rider and driver account status.
	TopicAccountStatus = "payment.account.status.v1"
)

var (
	noDriverFound      = name(&dispatchv1.NoDriverFound{})
	tripCompleted      = name(&tripv1.TripCompleted{})
	outstandingChanged = name(&paymentsv1.RiderOutstandingChanged{})
)

func name(m proto.Message) string { return string(m.ProtoReflect().Descriptor().FullName()) }

// DispatchOutcomes handles dispatch.offer.lifecycle.v1: NoDriverFound ends the search;
// the topic's other events are not trip's concern. Handling is idempotent because the
// transition checks the search round and state.
func DispatchOutcomes(svc *app.Service) kafkax.Handler {
	return func(ctx context.Context, r *kgo.Record) error {
		if kafkax.Header(r, kafkax.HeaderType) != noDriverFound {
			return nil
		}
		var e dispatchv1.NoDriverFound
		if err := proto.Unmarshal(r.Value, &e); err != nil {
			return apperr.Wrap(apperr.Invalid, "", err) // poison: straight to the DLQ
		}
		err := svc.NoDriverFound(ctx, e.GetJobId(), int(e.GetSearchRound()))
		if apperr.KindOf(err) == apperr.NotFound {
			return nil // not a ride this service knows
		}
		return err
	}
}

// FareFinaliser handles trip.trip.lifecycle.v1: each TripCompleted is finalised (trip TSD
// §5.3 step 2). Retries back off in the consumer; a trip that stays pending is settled by
// the sweeper at the upfront fare after TRP-P-08.
func FareFinaliser(svc *app.Service) kafkax.Handler {
	return func(ctx context.Context, r *kgo.Record) error {
		if kafkax.Header(r, kafkax.HeaderType) != tripCompleted {
			return nil
		}
		var e tripv1.TripCompleted
		if err := proto.Unmarshal(r.Value, &e); err != nil {
			return apperr.Wrap(apperr.Invalid, "", err)
		}
		return svc.FinalizeFare(ctx, e.GetTripId())
	}
}

// PaymentBlocks handles payment.account.status.v1: RiderOutstandingChanged keeps the local
// booking block (PAY-BR-05). Events for one rider share a partition, so the latest wins.
func PaymentBlocks(svc *app.Service) kafkax.Handler {
	return func(ctx context.Context, r *kgo.Record) error {
		if kafkax.Header(r, kafkax.HeaderType) != outstandingChanged {
			return nil
		}
		var e paymentsv1.RiderOutstandingChanged
		if err := proto.Unmarshal(r.Value, &e); err != nil {
			return apperr.Wrap(apperr.Invalid, "", err)
		}
		return svc.RiderOutstanding(ctx, e.GetRiderId(), e.GetBlocked(), e.GetBlockingMinor())
	}
}
