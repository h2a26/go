// Package sos is the app BFFs' side of an SOS (trust-safety TSD §5.1, §6): RaiseSos with a
// few quick retries, and when trust-safety still cannot take it, a SosFallback record on
// safety.sos.fallback.v1 that notification pages from and trust-safety imports on
// recovery. The app has already shown Call 999, so the user is never left waiting long.
package sos

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"

	commonv1 "github.com/h2a26/go/gen/rh/common/v1"
	safetyv1 "github.com/h2a26/go/gen/rh/safety/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/internal/kafkax"
)

// Topic is safety.sos.fallback.v1, key trip_id.
const Topic = "safety.sos.fallback.v1"

// Producer is what the fallback needs of a Kafka client.
type Producer interface {
	ProduceSync(ctx context.Context, rs ...*kgo.Record) kgo.ProduceResults
}

// Raiser raises SOS for one BFF.
type Raiser struct {
	Safety   safetyv1.SafetyServiceClient
	Producer Producer
	Source   string // CloudEvents source, "/rider-bff"
	// Attempts and Backoff bound the direct tries (default 3, 200 ms).
	Attempts int
	Backoff  time.Duration
}

// Raise returns trust-safety's answer, or queued=true after writing the fallback record. A
// refusal (not found, invalid) is returned as is: retrying or queueing would not help.
func (r Raiser) Raise(ctx context.Context, tripID, userID, role string, point *commonv1.LatLng) (*safetyv1.RaiseSosResponse, bool, error) {
	attempts, backoff := r.Attempts, r.Backoff
	if attempts <= 0 {
		attempts = 3
	}
	if backoff <= 0 {
		backoff = 200 * time.Millisecond
	}
	req := &safetyv1.RaiseSosRequest{TripId: tripID, UserId: userID, Role: role, Point: point}
	var err error
	for i := range attempts {
		if i > 0 {
			time.Sleep(backoff * time.Duration(i))
		}
		actx, cancel := context.WithTimeout(ctx, time.Second)
		res, cerr := r.Safety.RaiseSos(actx, req)
		cancel()
		if cerr == nil {
			return res, false, nil
		}
		err = grpcx.FromStatus(cerr)
		if k := apperr.KindOf(err); k != apperr.Unavailable && k != apperr.Internal {
			return nil, false, err
		}
	}
	now := time.Now()
	b, merr := proto.Marshal(&safetyv1.SosFallback{TripId: tripID, UserId: userID, Role: role, Point: point, AtMs: now.UnixMilli()})
	if merr != nil {
		return nil, false, merr
	}
	rec := &kgo.Record{Topic: Topic, Key: []byte(tripID), Value: b, Partition: kafkax.AutoPartition}
	kafkax.SetCloudEvent(rec, uuid.NewString(), "rh.safety.v1.SosFallback", r.Source, now)
	kafkax.Inject(ctx, rec)
	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if perr := r.Producer.ProduceSync(pctx, rec).FirstErr(); perr != nil {
		return nil, false, apperr.Wrap(apperr.Unavailable, "", perr)
	}
	return nil, true, nil
}
