package grpcx

import (
	"context"
	"errors"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/h2a26/go/internal/apperr"
)

// ClientOptions configure Dial.
type ClientOptions struct {
	// Timeout applies to calls whose context has no deadline (default 2 s): a call never
	// waits forever on a slow dependency.
	Timeout time.Duration
	// Interceptors run after the default deadline is set, e.g. the BFFs' forwarding of the
	// caller's identity (bffkit.Forward).
	Interceptors []grpc.UnaryClientInterceptor
}

// Dial connects to target ("dns:///trip.trip.svc:9100" in Kubernetes, "localhost:9100"
// locally) with round-robin balancing across all resolved pods (ADR-0005), tracing, and
// a default deadline. It connects at once and never goes idle. With the process's mesh
// in mtls mode (UseMesh) it presents the service's certificate; in mesh mode it speaks
// plaintext to the local ztunnel, which does the mTLS (ADR-0005, ADR-0017).
func Dial(target string, o ClientOptions) (*grpc.ClientConn, error) {
	timeout := o.Timeout
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	creds := insecure.NewCredentials()
	if m := processMesh.Load(); m.mtls() {
		creds = m.clientCreds()
	}
	cc, err := grpc.NewClient(target,
		grpc.WithTransportCredentials(creds),
		grpc.WithStatsHandler(otelgrpc.NewClientHandler()),
		grpc.WithDefaultServiceConfig(`{"loadBalancingConfig":[{"round_robin":{}}]}`),
		// The config above is the only one: no _grpc_config TXT lookup, which a slow
		// resolver turns into seconds before the first address is used.
		grpc.WithDisableServiceConfig(),
		// A peer that refused us (still starting, restarting) is retried within 2s, not
		// after the default backoff's minutes, so a call soon after finds it ready.
		grpc.WithConnectParams(grpc.ConnectParams{Backoff: backoff.Config{BaseDelay: 100 * time.Millisecond,
			Multiplier: 1.6, Jitter: 0.2, MaxDelay: 2 * time.Second}, MinConnectTimeout: 5 * time.Second}),
		grpc.WithIdleTimeout(0), // an idle channel would re-resolve on its next call
		grpc.WithChainUnaryInterceptor(append([]grpc.UnaryClientInterceptor{func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
			if _, ok := ctx.Deadline(); !ok {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, timeout)
				defer cancel()
			}
			return invoker(ctx, method, req, reply, cc, opts...)
		}}, o.Interceptors...)...),
	)
	if err != nil {
		return nil, err
	}
	// Resolve and connect now, not on the first call: name resolution alone can take
	// hundreds of milliseconds (360 ms for "localhost" on macOS), which would blow a
	// tight first deadline such as trip's 300 ms position lookup at arrival.
	cc.Connect()
	return cc, nil
}

var codeKinds = map[codes.Code]apperr.Kind{
	codes.InvalidArgument: apperr.Invalid, codes.NotFound: apperr.NotFound, codes.FailedPrecondition: apperr.FailedPrecondition,
	codes.AlreadyExists: apperr.AlreadyExists, codes.Unavailable: apperr.Unavailable, codes.DeadlineExceeded: apperr.Unavailable,
	codes.ResourceExhausted: apperr.Unavailable, codes.Unauthenticated: apperr.Unauthenticated, codes.PermissionDenied: apperr.PermissionDenied,
}

// FromStatus turns an error from a gRPC call into an *apperr.Error with the callee's
// reason, so application code handles local and remote failures the same way.
func FromStatus(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return apperr.Wrap(apperr.Unavailable, "", err)
	}
	st, ok := status.FromError(err)
	if !ok {
		return err
	}
	kind, ok := codeKinds[st.Code()]
	if !ok {
		kind = apperr.Internal
	}
	reason := ""
	for _, d := range st.Details() {
		if ei, ok := d.(*errdetails.ErrorInfo); ok {
			reason = ei.GetReason()
		}
	}
	msg := st.Message()
	if kind == apperr.Unavailable && reason == "" {
		// A transport failure's message names hosts and ports; callers relay Msg to their
		// own callers, so it stays generic and the cause stays in Err for the logs.
		msg = "dependency unavailable"
	}
	return &apperr.Error{Kind: kind, Reason: reason, Msg: msg, Err: err}
}
