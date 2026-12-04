package grpcx

import (
	"testing"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
)

// newBare builds a server with NewServer's interceptors but a custom health service.
func newBare(t *testing.T, h healthpb.HealthServer) *grpc.Server {
	t.Helper()
	s := grpc.NewServer(
		grpc.StatsHandler(otelgrpc.NewServerHandler()),
		grpc.ChainUnaryInterceptor(accessLog, recoverUnary, mapErrorsUnary("trip.rh")),
		grpc.ConnectionTimeout(time.Second),
	)
	healthpb.RegisterHealthServer(s, h)
	return s
}
