// Package obs is the platform kit's observability set-up (ADR-0014): a JSON slog logger
// whose every line carries trace_id and span_id from the context, OpenTelemetry tracer
// and meter providers exporting over OTLP, W3C Trace Context propagation, and typed,
// PII-safe log attributes.
//
// A service calls Setup once in main and logs only with the slog *Context methods:
//
//	tel, err := obs.Setup(ctx, obs.ConfigFromEnv("trip", version))
//	if err != nil { ... }
//	defer tel.Shutdown(context.Background())
//	slog.InfoContext(ctx, "trip created", obs.TripID(id), obs.RiderID(rider))
//
// Services never read or write traceparent themselves; the gRPC, HTTP, Kafka and outbox
// packages of the platform kit propagate it through the global propagator set here.
package obs
