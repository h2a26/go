package deviceapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"connectrpc.com/connect"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/genproto/googleapis/rpc/errdetails"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/obs"
)

var tracer = otel.Tracer("github.com/h2a26/go/services/device-gateway")

var kindCodes = map[apperr.Kind]connect.Code{
	apperr.Internal: connect.CodeInternal, apperr.Invalid: connect.CodeInvalidArgument, apperr.NotFound: connect.CodeNotFound,
	apperr.FailedPrecondition: connect.CodeFailedPrecondition, apperr.AlreadyExists: connect.CodeAlreadyExists,
	apperr.Unavailable: connect.CodeUnavailable, apperr.Unauthenticated: connect.CodeUnauthenticated,
	apperr.PermissionDenied: connect.CodePermissionDenied,
}

// toConnect maps an application error the way grpcx.ToStatus does for gRPC (conventions §5):
// the kind becomes the code, the reason travels as ErrorInfo, and anything internal gets a
// generic message so nothing about the servers leaks to apps.
func toConnect(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := errors.AsType[*connect.Error](err); ok {
		return err
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return connect.NewError(connect.CodeDeadlineExceeded, errors.New("deadline exceeded"))
	case errors.Is(err, context.Canceled):
		return connect.NewError(connect.CodeCanceled, errors.New("canceled"))
	}
	var ae *apperr.Error
	if !errors.As(err, &ae) || ae.Kind == apperr.Internal {
		return &causeErr{err: connect.NewError(connect.CodeInternal, errors.New("internal error")), cause: err}
	}
	msg := ae.Msg
	if msg == "" {
		msg = ae.Reason
	}
	out := connect.NewError(kindCodes[ae.Kind], errors.New(msg))
	if ae.Reason != "" {
		if d, derr := connect.NewErrorDetail(&errdetails.ErrorInfo{Reason: ae.Reason, Domain: "device-gateway.rh"}); derr == nil {
			out.AddDetail(d)
		}
	}
	return out
}

// causeErr keeps the real cause of an INTERNAL error for the access log.
type causeErr struct {
	err   *connect.Error
	cause error
}

func (e *causeErr) Error() string { return e.err.Error() }
func (e *causeErr) Unwrap() error { return e.err }

// Observability is the gateway's interceptor: a server span per call continuing the app's
// traceparent (ADR-0014 D3), error mapping, and one access-log line per call (D5).
type Observability struct{}

var _ connect.Interceptor = Observability{}

// traceResponse is the header that lets an app quote the trace of its call (ADR-0014 D2).
const traceResponse = "Traceresponse"

func start(ctx context.Context, procedure string, h http.Header) (context.Context, trace.Span) {
	ctx = otel.GetTextMapPropagator().Extract(ctx, propagation.HeaderCarrier(h))
	return tracer.Start(ctx, procedure, trace.WithSpanKind(trace.SpanKindServer),
		trace.WithAttributes(attribute.String("rpc.system", "connect"), attribute.String("rpc.method", procedure)))
}

func finish(ctx context.Context, span trace.Span, procedure, peer string, t0 time.Time, err error) error {
	err = toConnect(err)
	code := "ok"
	level := slog.LevelInfo
	attrs := []slog.Attr{slog.String("rpc.method", procedure), obs.Duration("duration_ms", time.Since(t0))}
	if err != nil {
		c := connect.CodeOf(err)
		code = c.String()
		switch c {
		case connect.CodeInternal, connect.CodeUnknown, connect.CodeDataLoss, connect.CodeUnimplemented:
			level = slog.LevelError
		case connect.CodeUnavailable, connect.CodeDeadlineExceeded, connect.CodeResourceExhausted:
			level = slog.LevelWarn
		}
		msg := err.Error()
		var ce *causeErr
		if errors.As(err, &ce) {
			msg = ce.cause.Error()
		}
		attrs = append(attrs, slog.String("error", msg))
		span.SetStatus(codes.Error, code)
	}
	attrs = append(attrs, slog.String("rpc.code", code))
	if peer != "" {
		attrs = append(attrs, slog.String("peer", peer))
	}
	span.End()
	slog.LogAttrs(ctx, level, "rpc handled", attrs...)
	var ce *causeErr
	if errors.As(err, &ce) {
		return ce.err
	}
	return err
}

func (Observability) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		t0 := time.Now()
		ctx, span := start(ctx, req.Spec().Procedure, req.Header())
		id := obs.TraceResponse(ctx) // finish ends the span
		res, err := next(ctx, req)
		if err = finish(ctx, span, req.Spec().Procedure, req.Peer().Addr, t0, err); err != nil {
			if ce, ok := errors.AsType[*connect.Error](err); ok {
				ce.Meta().Set(traceResponse, id)
			}
			return res, err
		}
		res.Header().Set(traceResponse, id)
		return res, nil
	}
}

func (Observability) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return next
}

func (Observability) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return func(ctx context.Context, conn connect.StreamingHandlerConn) error {
		t0 := time.Now()
		ctx, span := start(ctx, conn.Spec().Procedure, conn.RequestHeader())
		conn.ResponseHeader().Set(traceResponse, obs.TraceResponse(ctx))
		return finish(ctx, span, conn.Spec().Procedure, conn.Peer().Addr, t0, next(ctx, conn))
	}
}
