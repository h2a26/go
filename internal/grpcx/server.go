// Package grpcx sets up internal gRPC servers and clients the same way in every service
// (ADR-0005, ADR-0014): OpenTelemetry spans and trace propagation, panic recovery, one
// access-log line per RPC, apperr → status mapping with ErrorInfo, keepalive settings
// for client-side load balancing, and the standard health service.
package grpcx

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/reflection"
	"google.golang.org/grpc/status"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/obs"
)

// ServerOptions configure NewServer.
type ServerOptions struct {
	// Service names the ErrorInfo domain, for example "trip.rh".
	Service string
	// Reflection exposes the schema for grpcurl; on locally only.
	Reflection bool
	// MaxConnectionAge makes clients re-resolve DNS and spread onto new pods (ADR-0005);
	// grpc-go adds ±10% jitter. Default 5 minutes.
	MaxConnectionAge time.Duration
	// Interceptors run inside the standard ones, so their errors are mapped and logged
	// (authn.UnaryServerInterceptor goes here).
	Interceptors []grpc.UnaryServerInterceptor
	// Policy says which services may call each RPC (ADR-0017, internal/rpcpolicy). It is
	// enforced when the process's mesh (UseMesh) is in mtls mode; anything not listed is
	// denied.
	Policy Policy
	// MaxRecvBytes bounds a request message (default 4 MiB).
	MaxRecvBytes int
}

// Server is a gRPC server with its health service.
type Server struct {
	*grpc.Server
	Health *health.Server
}

// NewServer returns a server with the standard interceptors. Register services on it,
// then mark them serving with Health.SetServingStatus.
func NewServer(o ServerOptions) *Server {
	age := o.MaxConnectionAge
	if age <= 0 {
		age = 5 * time.Minute
	}
	maxRecv := o.MaxRecvBytes
	if maxRecv <= 0 {
		maxRecv = 4 << 20
	}
	m := processMesh.Load()
	unary := append([]grpc.UnaryServerInterceptor{accessLog, recoverUnary, mapErrorsUnary(o.Service), policyUnary(m, o.Policy)}, o.Interceptors...)
	opts := []grpc.ServerOption{grpc.MaxRecvMsgSize(maxRecv)}
	if m.mtls() {
		opts = append(opts, grpc.Creds(m.serverCreds()))
	}
	s := grpc.NewServer(append(opts,
		grpc.StatsHandler(otelgrpc.NewServerHandler()),
		grpc.ChainUnaryInterceptor(unary...),
		grpc.ChainStreamInterceptor(accessLogStream, recoverStream, mapErrorsStream(o.Service), policyStream(m, o.Policy)),
		grpc.KeepaliveParams(keepalive.ServerParameters{MaxConnectionAge: age, MaxConnectionAgeGrace: 20 * time.Second}),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{MinTime: 10 * time.Second, PermitWithoutStream: true}),
	)...)
	h := health.NewServer()
	healthpb.RegisterHealthServer(s, h)
	if o.Reflection {
		reflection.Register(s)
	}
	return &Server{Server: s, Health: h}
}

// Drain marks the server not serving and stops it gracefully within ctx's deadline,
// then forcefully (the conventions' "drain RPCs" step).
func (s *Server) Drain(ctx context.Context) error {
	s.Health.Shutdown()
	done := make(chan struct{})
	go func() { s.GracefulStop(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		s.Stop()
		return fmt.Errorf("grpc: forced stop: %w", ctx.Err())
	}
}

// accessLog writes one line per RPC (ADR-0014 D5): INFO when it succeeded or the caller
// was at fault, ERROR with the cause when the server failed.
func accessLog(ctx context.Context, req any, info *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
	t0 := time.Now()
	resp, err := h(ctx, req)
	logRPC(ctx, info.FullMethod, t0, err)
	return resp, err
}

func accessLogStream(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, h grpc.StreamHandler) error {
	t0 := time.Now()
	err := h(srv, ss)
	logRPC(ss.Context(), info.FullMethod, t0, err)
	return err
}

func logRPC(ctx context.Context, method string, t0 time.Time, err error) {
	st := status.Convert(err)
	attrs := []slog.Attr{slog.String("rpc.method", method), slog.String("rpc.code", st.Code().String()),
		obs.Duration("duration_ms", time.Since(t0))}
	if p, ok := peer.FromContext(ctx); ok && p.Addr != nil {
		attrs = append(attrs, slog.String("peer", p.Addr.String()))
	}
	level := slog.LevelInfo
	switch st.Code() {
	case codes.OK:
	case codes.Internal, codes.Unknown, codes.DataLoss, codes.Unimplemented:
		level = slog.LevelError
	case codes.Unavailable, codes.DeadlineExceeded, codes.ResourceExhausted, codes.Aborted:
		level = slog.LevelWarn
	}
	if err != nil {
		msg := st.Message()
		var se *statusErr
		if errors.As(err, &se) {
			msg = se.cause.Error()
		}
		attrs = append(attrs, slog.String("error", msg))
		for _, d := range st.Details() {
			if ei, ok := d.(*errdetails.ErrorInfo); ok {
				attrs = append(attrs, slog.String("reason", ei.GetReason()))
			}
		}
	}
	slog.LogAttrs(ctx, level, "rpc handled", attrs...)
}

func recoverUnary(ctx context.Context, req any, info *grpc.UnaryServerInfo, h grpc.UnaryHandler) (resp any, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = panicked(ctx, info.FullMethod, r)
		}
	}()
	return h(ctx, req)
}

func recoverStream(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, h grpc.StreamHandler) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = panicked(ss.Context(), info.FullMethod, r)
		}
	}()
	return h(srv, ss)
}

func panicked(ctx context.Context, method string, r any) error {
	slog.ErrorContext(ctx, "panic in handler", "rpc.method", method, "panic", fmt.Sprint(r), "stack", string(debug.Stack()))
	return status.Error(codes.Internal, "internal error")
}

func mapErrorsUnary(service string) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
		resp, err := h(ctx, req)
		return resp, ToStatus(service, err)
	}
}

func mapErrorsStream(service string) grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, h grpc.StreamHandler) error {
		return ToStatus(service, h(srv, ss))
	}
}

var kindCodes = map[apperr.Kind]codes.Code{
	apperr.Internal: codes.Internal, apperr.Invalid: codes.InvalidArgument, apperr.NotFound: codes.NotFound,
	apperr.FailedPrecondition: codes.FailedPrecondition, apperr.AlreadyExists: codes.AlreadyExists,
	apperr.Unavailable: codes.Unavailable, apperr.Unauthenticated: codes.Unauthenticated,
	apperr.PermissionDenied: codes.PermissionDenied,
}

// statusErr is the status a caller gets and the cause the access log records, so a
// generic message to the caller does not hide why the call failed.
type statusErr struct {
	st    *status.Status
	cause error
}

func (e *statusErr) Error() string              { return e.st.Err().Error() }
func (e *statusErr) GRPCStatus() *status.Status { return e.st }

// ToStatus maps an application error to a gRPC status (conventions §5): an *apperr.Error
// keeps its kind and carries its reason as ErrorInfo; context errors keep their codes;
// INTERNAL and anything else get a generic message, so internals never leak to callers.
func ToStatus(service string, err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return status.Error(codes.DeadlineExceeded, "deadline exceeded")
	case errors.Is(err, context.Canceled):
		return status.Error(codes.Canceled, "canceled")
	}
	var ae *apperr.Error
	if !errors.As(err, &ae) {
		// A status the handler built itself goes out as is; checked after apperr, because an
		// apperr from FromStatus wraps the upstream status, whose message must not leak.
		if _, ok := err.(interface{ GRPCStatus() *status.Status }); ok {
			return err
		}
		return &statusErr{st: status.New(codes.Internal, "internal error"), cause: err}
	}
	msg := ae.Msg
	if msg == "" {
		msg = ae.Reason
	}
	st := status.New(kindCodes[ae.Kind], msg)
	if ae.Kind == apperr.Internal {
		st = status.New(codes.Internal, "internal error")
	}
	if ae.Reason != "" {
		if d, derr := st.WithDetails(&errdetails.ErrorInfo{Reason: ae.Reason, Domain: service}); derr == nil {
			st = d
		}
	}
	return &statusErr{st: st, cause: err}
}
