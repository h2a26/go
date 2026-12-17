// Package events handles the Kafka events trust-safety consumes (TSD §4, slice T1):
// ts-share ends share links when their trip ends; ts-sos-import turns the BFFs' fallback
// SOS records into cases.
package events

import (
	"context"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"

	safetyv1 "github.com/h2a26/go/gen/rh/safety/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/kafkax"
	"github.com/h2a26/go/services/trust-safety/internal/app"
)

// Topics trust-safety consumes.
const (
	TopicTripLifecycle = "trip.trip.lifecycle.v1"
	TopicSosFallback   = "safety.sos.fallback.v1"
)

func name(m proto.Message) string { return string(m.ProtoReflect().Descriptor().FullName()) }

var (
	tripCompleted = name(&tripv1.TripCompleted{})
	tripCancelled = name(&tripv1.TripCancelled{})
	sosFallback   = name(&safetyv1.SosFallback{})
)

func decode(r *kgo.Record, m proto.Message) error {
	if err := proto.Unmarshal(r.Value, m); err != nil {
		return apperr.Wrap(apperr.Invalid, "", err)
	}
	return nil
}

// Share handles trip.trip.lifecycle.v1 for ts-share: link expiry and the trip-end evidence
// task, both idempotent.
func Share(svc *app.Service) kafkax.Handler {
	return func(ctx context.Context, r *kgo.Record) error {
		var tripID string
		var at int64
		var finalSeq uint64
		switch kafkax.Header(r, kafkax.HeaderType) {
		case tripCompleted:
			var e tripv1.TripCompleted
			if err := decode(r, &e); err != nil {
				return err
			}
			tripID, at, finalSeq = e.GetTripId(), e.GetAtMs(), e.GetFinalSeq()
		case tripCancelled:
			var e tripv1.TripCancelled
			if err := decode(r, &e); err != nil {
				return err
			}
			tripID, at = e.GetTripId(), e.GetAtMs()
		default:
			return nil
		}
		return svc.TripEnded(ctx, tripID, time.UnixMilli(at).UTC(), finalSeq)
	}
}

// Fallback handles safety.sos.fallback.v1 for ts-sos-import; RaiseSos is idempotent on the trip.
func Fallback(svc *app.Service) kafkax.Handler {
	return func(ctx context.Context, r *kgo.Record) error {
		if kafkax.Header(r, kafkax.HeaderType) != sosFallback {
			return nil
		}
		var e safetyv1.SosFallback
		if err := decode(r, &e); err != nil {
			return err
		}
		return svc.ImportFallback(ctx, &e)
	}
}
