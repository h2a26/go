package kafkax

import (
	"context"
	"testing"

	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

func TestPartitionerHonoursExplicitPartition(t *testing.T) {
	p := partitioner{keyed: kgo.StickyKeyPartitioner(nil)}.ForTopic("t")
	if got := p.Partition(&kgo.Record{Partition: 4, Key: []byte("x")}, 6); got != 4 {
		t.Fatalf("explicit partition %d", got)
	}
	a := p.Partition(&kgo.Record{Partition: AutoPartition, Key: []byte("trip-1")}, 6)
	for range 10 {
		if b := p.Partition(&kgo.Record{Partition: AutoPartition, Key: []byte("trip-1")}, 6); b != a {
			t.Fatal("one key landed on two partitions")
		}
	}
}

func TestTraceContextRoundTripsThroughHeaders(t *testing.T) {
	otel.SetTextMapPropagator(propagation.TraceContext{})
	ctx, span := sdktrace.NewTracerProvider().Tracer("t").Start(context.Background(), "produce")
	defer span.End()
	r := &kgo.Record{}
	SetHeader(r, HeaderType, "x")
	Inject(ctx, r)
	if Header(r, "traceparent") == "" {
		t.Fatal("no traceparent header")
	}
	got := trace.SpanContextFromContext(Extract(context.Background(), r))
	if got.TraceID() != span.SpanContext().TraceID() || !got.IsRemote() {
		t.Fatalf("extracted %v", got)
	}
}
