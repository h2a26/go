// Package events handles the Kafka events pricing consumes and the SurgeUpdated it
// produces (pricing TSD §4).
package events

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"

	dispatchv1 "github.com/h2a26/go/gen/rh/dispatch/v1"
	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	safetyv1 "github.com/h2a26/go/gen/rh/safety/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/kafkax"
	"github.com/h2a26/go/services/pricing/internal/app"
	"github.com/h2a26/go/services/pricing/internal/geo"
)

// Topics.
const (
	TopicTripLifecycle = "trip.trip.lifecycle.v1"
	TopicOffers        = "dispatch.offer.lifecycle.v1"
	TopicSurge         = "pricing.surge.updated.v1"
	TopicCharges       = "payment.charge.lifecycle.v1"
	TopicPayouts       = "payment.payout.lifecycle.v1"
	TopicAccount       = "payment.account.status.v1"
	TopicSafety        = "safety.case.lifecycle.v1"
)

func typeOf(m proto.Message) string { return string(m.ProtoReflect().Descriptor().FullName()) }

var (
	tripRequested = typeOf(&tripv1.TripRequested{})
	riskFlagged   = typeOf(&safetyv1.RiskFlagged{})
	tripCancelled = typeOf(&tripv1.TripCancelled{})
	fareFinalized = typeOf(&tripv1.FareFinalized{})
	noDriverFound = typeOf(&dispatchv1.NoDriverFound{})
	surgeUpdated  = typeOf(&pricingv1.SurgeUpdated{})
	refunded      = typeOf(&paymentsv1.Refunded{})
	redirected    = typeOf(&paymentsv1.RefundRedirected{})
	outstanding   = typeOf(&paymentsv1.RiderOutstandingChanged{})
)

func decode(r *kgo.Record, m proto.Message) error {
	if err := proto.Unmarshal(r.Value, m); err != nil {
		return apperr.Wrap(apperr.Invalid, "", err) // poison: straight to the DLQ
	}
	return nil
}

// eventID is the CloudEvents id; processed_events wants a UUID, so anything else is poison.
func eventID(r *kgo.Record) (string, error) {
	id := kafkax.Header(r, kafkax.HeaderID)
	if _, err := uuid.Parse(id); err != nil {
		return "", apperr.New(apperr.Invalid, "", "event without a UUID ce_id")
	}
	return id, nil
}

func requested(r *kgo.Record) (app.TripRequested, error) {
	var m tripv1.TripRequested
	if err := decode(r, &m); err != nil {
		return app.TripRequested{}, err
	}
	id, err := eventID(r)
	if err != nil {
		return app.TripRequested{}, err
	}
	return app.TripRequested{EventID: id, TripID: m.GetTripId(), RiderID: m.GetRiderId(), QuoteID: m.GetQuoteId(), Tier: m.GetTier(),
		Pickup: geo.Point{LatE7: m.GetPickup().GetLatE7(), LngE7: m.GetPickup().GetLngE7()}, At: time.UnixMilli(m.GetAtMs()).UTC()}, nil
}

// Demand (group prc-demand) counts bookings and unmet searches per res-7 cell for surge.
func Demand(svc *app.Service) kafkax.Handler {
	return func(ctx context.Context, r *kgo.Record) error {
		switch kafkax.Header(r, kafkax.HeaderType) {
		case tripRequested:
			e, err := requested(r)
			if err != nil {
				return err
			}
			return svc.CountBooking(ctx, e)
		case noDriverFound:
			var m dispatchv1.NoDriverFound
			if err := decode(r, &m); err != nil {
				return err
			}
			id, err := eventID(r)
			if err != nil {
				return err
			}
			return svc.CountNoDriver(ctx, id, m.GetJobId(), time.UnixMilli(m.GetAtMs()).UTC())
		}
		return nil
	}
}

// Promo (group prc-promo) follows each promo reservation through its trip, and keeps
// trust-safety's promo blocks on riders (SAF-BR-05).
func Promo(svc *app.Service) kafkax.Handler {
	return func(ctx context.Context, r *kgo.Record) error {
		switch kafkax.Header(r, kafkax.HeaderType) {
		case riskFlagged: // trust-safety's promo blocks (SAF-BR-05)
			var m safetyv1.RiskFlagged
			if err := decode(r, &m); err != nil {
				return err
			}
			if m.GetAction() != "BLOCK_PROMO" || m.GetSubjectType() != "RIDER" || svc.PromoBlocks == nil {
				return nil
			}
			return svc.PromoBlocks.SetPromoBlock(ctx, m.GetFlagId(), m.GetSubjectId(), m.GetCleared())
		case tripRequested:
			e, err := requested(r)
			if err != nil {
				return err
			}
			return svc.AttachTrip(ctx, e)
		case tripCancelled:
			var m tripv1.TripCancelled
			if err := decode(r, &m); err != nil {
				return err
			}
			id, err := eventID(r)
			if err != nil {
				return err
			}
			return svc.TripCancelled(ctx, id, m.GetTripId())
		case fareFinalized:
			var m tripv1.FareFinalized
			if err := decode(r, &m); err != nil {
				return err
			}
			id, err := eventID(r)
			if err != nil {
				return err
			}
			return svc.FareFinalized(ctx, id, m.GetTripId(), m.GetPromoDiscountMinor())
		}
		return nil
	}
}

// Voucher (group prc-voucher) issues refund vouchers and follows each through its trip
// (PAY-BR-18): Refunded to a VOUCHER, or a bank transfer redirected to one (PAY-BR-31),
// issues one; a booking reserves it; the final fare consumes what it used; a cancellation
// gives it back.
func Voucher(svc *app.Service) kafkax.Handler {
	return func(ctx context.Context, r *kgo.Record) error {
		typ := kafkax.Header(r, kafkax.HeaderType)
		if typ != refunded && typ != redirected && typ != tripRequested && typ != tripCancelled && typ != fareFinalized {
			return nil
		}
		id, err := eventID(r)
		if err != nil {
			return err
		}
		switch typ {
		case refunded:
			var m paymentsv1.Refunded
			if err := decode(r, &m); err != nil {
				return err
			}
			if m.GetDestination() != "VOUCHER" {
				return nil
			}
			return svc.IssueVoucher(ctx, app.VoucherRefund{EventID: id, RefundID: m.GetRefundId(), RiderID: m.GetRiderId(),
				Amount: m.GetAmountMinor(), ExpiresAt: time.UnixMilli(m.GetVoucherExpiresAtMs()).UTC()})
		case redirected:
			var m paymentsv1.RefundRedirected
			if err := decode(r, &m); err != nil {
				return err
			}
			return svc.IssueVoucher(ctx, app.VoucherRefund{EventID: id, RefundID: m.GetRefundId(), RiderID: m.GetRiderId(),
				Amount: m.GetAmountMinor(), ExpiresAt: time.UnixMilli(m.GetVoucherExpiresAtMs()).UTC()})
		case tripRequested:
			e, err := requested(r)
			if err != nil {
				return err
			}
			return svc.VoucherBooked(ctx, e)
		case tripCancelled:
			var m tripv1.TripCancelled
			if err := decode(r, &m); err != nil {
				return err
			}
			return svc.VoucherTrip(ctx, id, m.GetTripId(), false, 0)
		default:
			var m tripv1.FareFinalized
			if err := decode(r, &m); err != nil {
				return err
			}
			return svc.VoucherTrip(ctx, id, m.GetTripId(), true, m.GetBreakdown().GetRider().GetVoucherMinor())
		}
	}
}

// Carry (group prc-carry) keeps carry:{rider} from payments' RiderOutstandingChanged
// (PAY-BR-13).
func Carry(svc *app.Service) kafkax.Handler {
	return func(ctx context.Context, r *kgo.Record) error {
		if kafkax.Header(r, kafkax.HeaderType) != outstanding {
			return nil
		}
		var m paymentsv1.RiderOutstandingChanged
		if err := decode(r, &m); err != nil {
			return err
		}
		items := make([]app.OutstandingItem, 0, len(m.GetItems()))
		for _, it := range m.GetItems() {
			items = append(items, app.OutstandingItem{TripID: it.GetTripId(), Kind: it.GetKind(), State: it.GetState(),
				Amount: it.GetAmountMinor()})
		}
		return svc.OutstandingChanged(ctx, m.GetRiderId(), items, time.UnixMilli(m.GetAtMs()).UTC())
	}
}

// Surge produces SurgeUpdated to pricing.surge.updated.v1, key city.
type Surge struct {
	Producer *kgo.Client
	Source   string
}

var _ app.SurgeEvents = Surge{}

// SurgeUpdated implements app.SurgeEvents.
func (s Surge) SurgeUpdated(ctx context.Context, e *pricingv1.SurgeUpdated) error {
	v, err := proto.Marshal(e)
	if err != nil {
		return err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return err
	}
	rec := &kgo.Record{Topic: TopicSurge, Key: []byte(e.GetCity()), Value: v, Partition: kafkax.AutoPartition}
	kafkax.SetCloudEvent(rec, id.String(), surgeUpdated, s.Source, time.UnixMilli(e.GetAtMs()))
	kafkax.Inject(ctx, rec)
	return s.Producer.ProduceSync(ctx, rec).FirstErr()
}
