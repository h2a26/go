package kafkax

import (
	"context"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel"
)

// CloudEvents binary-mode headers (ADR-0003): every record says what it is and who made it.
const (
	HeaderID     = "ce_id"
	HeaderType   = "ce_type"
	HeaderSource = "ce_source"
	HeaderTime   = "ce_time"
)

// Header returns the first value of header k, or "".
func Header(r *kgo.Record, k string) string {
	for _, h := range r.Headers {
		if h.Key == k {
			return string(h.Value)
		}
	}
	return ""
}

// SetHeader replaces or adds header k.
func SetHeader(r *kgo.Record, k, v string) {
	for i := range r.Headers {
		if r.Headers[i].Key == k {
			r.Headers[i].Value = []byte(v)
			return
		}
	}
	r.Headers = append(r.Headers, kgo.RecordHeader{Key: k, Value: []byte(v)})
}

// SetCloudEvent sets the CloudEvents headers.
func SetCloudEvent(r *kgo.Record, id, typ, source string, at time.Time) {
	SetHeader(r, HeaderID, id)
	SetHeader(r, HeaderType, typ)
	SetHeader(r, HeaderSource, source)
	SetHeader(r, HeaderTime, at.UTC().Format(time.RFC3339Nano))
}

// carrier adapts record headers to OpenTelemetry's TextMapCarrier.
type carrier struct{ r *kgo.Record }

func (c carrier) Get(k string) string { return Header(c.r, k) }
func (c carrier) Set(k, v string)     { SetHeader(c.r, k, v) }
func (c carrier) Keys() []string {
	ks := make([]string, len(c.r.Headers))
	for i, h := range c.r.Headers {
		ks[i] = h.Key
	}
	return ks
}

// Inject writes the trace context of ctx (traceparent, tracestate, baggage) into r's headers.
func Inject(ctx context.Context, r *kgo.Record) {
	otel.GetTextMapPropagator().Inject(ctx, carrier{r})
}

// Extract returns ctx carrying the remote span context found in r's headers.
func Extract(ctx context.Context, r *kgo.Record) context.Context {
	return otel.GetTextMapPropagator().Extract(ctx, carrier{r})
}
