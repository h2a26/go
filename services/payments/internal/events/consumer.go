// Package events handles the Kafka events payments consumes (TSD §4). One group, pay-trip,
// reads trip's lifecycle so a trip's request, fare and cancellation are handled in order;
// pay-debt reads ledger journals for the driver debt status.
package events

import (
	"context"

	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"

	ledgerv1 "github.com/h2a26/go/gen/rh/ledger/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/kafkax"
	"github.com/h2a26/go/services/payments/internal/app"
)

// Topics payments consumes.
const (
	TopicTripLifecycle = "trip.trip.lifecycle.v1"
	TopicJournals      = "ledger.journal.posted.v1"
)

func name(m proto.Message) string { return string(m.ProtoReflect().Descriptor().FullName()) }

var (
	tripRequested = name(&tripv1.TripRequested{})
	fareFinalized = name(&tripv1.FareFinalized{})
	tripCancelled = name(&tripv1.TripCancelled{})
	journalPosted = name(&ledgerv1.JournalPosted{})
)

func decode(r *kgo.Record, m proto.Message) error {
	if err := proto.Unmarshal(r.Value, m); err != nil {
		return apperr.Wrap(apperr.Invalid, "", err)
	}
	return nil
}

// Trips handles trip.trip.lifecycle.v1 for group pay-trip.
func Trips(svc *app.Service) kafkax.Handler {
	return func(ctx context.Context, r *kgo.Record) error {
		switch kafkax.Header(r, kafkax.HeaderType) {
		case tripRequested:
			var e tripv1.TripRequested
			if err := decode(r, &e); err != nil {
				return err
			}
			var carried []string
			for _, c := range e.GetCarried() {
				carried = append(carried, c.GetFromTripId())
			}
			return svc.TripRequested(ctx, e.GetTripId(), e.GetRiderId(), e.GetPaymentMethod(), e.GetUpfrontFareSen(), carried)
		case fareFinalized:
			var e tripv1.FareFinalized
			if err := decode(r, &e); err != nil {
				return err
			}
			return svc.FareFinalized(ctx, e.GetTripId(), e.GetRiderId(), e.GetPaymentMethod(), e.GetRiderTotalMinor())
		case tripCancelled:
			var e tripv1.TripCancelled
			if err := decode(r, &e); err != nil {
				return err
			}
			return svc.TripCancelled(ctx, e.GetTripId(), e.GetRiderId(), e.GetPaymentMethod(), e.GetFeeSen(), e.GetFeePayer())
		}
		return nil
	}
}

// Journals handles ledger.journal.posted.v1 for group pay-debt: every driver whose
// accounts a journal touched is re-evaluated.
func Journals(svc *app.Service) kafkax.Handler {
	return func(ctx context.Context, r *kgo.Record) error {
		if kafkax.Header(r, kafkax.HeaderType) != journalPosted {
			return nil
		}
		var e ledgerv1.JournalPosted
		if err := decode(r, &e); err != nil {
			return err
		}
		for _, d := range e.GetDriverIds() {
			if err := svc.DriverPositionChanged(ctx, d, e.GetTxnId()); err != nil {
				return err
			}
		}
		return nil
	}
}
