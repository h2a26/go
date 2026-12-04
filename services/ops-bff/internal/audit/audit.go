// Package audit writes staff actions to ops.audit.v1 (BFF TSD §5.5, OPS-BR-04).
package audit

import (
	"context"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"

	opsv1 "github.com/h2a26/go/gen/rh/ops/v1"
	"github.com/h2a26/go/internal/kafkax"
)

// Topic is the audit topic.
const Topic = "ops.audit.v1"

// Recorder stores an audit record durably (acks=all) before returning.
type Recorder interface {
	Record(ctx context.Context, r *opsv1.AuditRecorded) error
}

// Kafka produces records keyed by subject, so one subject's history stays in order.
type Kafka struct {
	Client *kgo.Client
	Source string
	// Timeout bounds a write; past it the action is refused rather than left waiting.
	Timeout time.Duration
}

// Record implements Recorder.
func (k Kafka) Record(ctx context.Context, a *opsv1.AuditRecorded) error {
	b, err := proto.Marshal(a)
	if err != nil {
		return err
	}
	rec := &kgo.Record{Topic: Topic, Key: []byte(a.GetSubjectType() + ":" + a.GetSubjectId()), Value: b, Partition: kafkax.AutoPartition}
	kafkax.SetCloudEvent(rec, a.GetAuditId()+":"+a.GetPhase(), "rh.ops.v1.AuditRecorded", k.Source, time.UnixMilli(a.GetAtMs()))
	kafkax.Inject(ctx, rec)
	t := k.Timeout
	if t <= 0 {
		t = 2 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, t)
	defer cancel()
	return k.Client.ProduceSync(ctx, rec).FirstErr()
}
