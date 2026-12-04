package obs

import (
	"context"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// TraceID returns the current trace ID, or "" outside a trace. BFFs put it in every
// RFC 9457 error body (NFR OBS-4).
func TraceID(ctx context.Context) string {
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		return sc.TraceID().String()
	}
	return ""
}

// TraceResponse is the W3C traceresponse header value for the current span, returned
// to clients so a support case can quote the trace (ADR-0014 D2).
func TraceResponse(ctx context.Context) string { return Traceparent(ctx) }

// Traceparent is the W3C traceparent value of the current span, or "" outside a trace.
// Device frames carry it so a driver's answer continues the trace (ADR-0014 D3).
func Traceparent(ctx context.Context) string {
	sc := trace.SpanContextFromContext(ctx)
	if !sc.IsValid() {
		return ""
	}
	return "00-" + sc.TraceID().String() + "-" + sc.SpanID().String() + "-" + sc.TraceFlags().String()
}

// RunJob runs one round of a background job in a new root span "job <name>", so the
// queries, calls, logs and events of a round share a trace ID like a request's do
// (ADR-0014). The span records fn's error.
func RunJob(ctx context.Context, name string, fn func(context.Context) error) error {
	ctx, span := otel.Tracer("github.com/h2a26/go/internal/obs").Start(ctx, "job "+name,
		trace.WithNewRoot(), trace.WithSpanKind(trace.SpanKindInternal), trace.WithAttributes(attribute.String("job", name)))
	defer span.End()
	err := fn(ctx)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	}
	return err
}
