package grpcx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"google.golang.org/grpc/codes"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"

	"github.com/h2a26/go/internal/apperr"
)

// A failing health check stands in for a service: the handler returns an apperr, panics
// or succeeds, and the client sees the mapped status while the server logs one line.
type fakeHealth struct {
	healthpb.UnimplementedHealthServer
	mode string
}

func (f *fakeHealth) Check(ctx context.Context, _ *healthpb.HealthCheckRequest) (*healthpb.HealthCheckResponse, error) {
	switch f.mode {
	case "illegal":
		return nil, apperr.New(apperr.FailedPrecondition, "ILLEGAL_TRANSITION", "trip is SEARCHING")
	case "panic":
		panic("boom")
	case "plain":
		return nil, context.DeadlineExceeded
	case "db":
		return nil, errors.New("dial tcp 10.0.0.5:5432: connection refused")
	}
	return &healthpb.HealthCheckResponse{Status: healthpb.HealthCheckResponse_SERVING}, nil
}

func TestServerMapsErrorsAndLogs(t *testing.T) {
	var buf bytes.Buffer
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	otel.SetTracerProvider(sdktrace.NewTracerProvider())
	otel.SetTextMapPropagator(propagation.TraceContext{})

	fh := &fakeHealth{}
	// A bare grpc server with our interceptors; the stock health service is replaced by the fake.
	s := NewServer(ServerOptions{Service: "trip.rh"})
	s.Stop()
	srv := newBare(t, fh)
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	go func() { _ = srv.Serve(ln) }()
	defer srv.Stop()

	cc, err := Dial(ln.Addr().String(), ClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer cc.Close()
	c := healthpb.NewHealthClient(cc)

	fh.mode = "illegal"
	_, err = c.Check(context.Background(), &healthpb.HealthCheckRequest{})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("code %v", status.Code(err))
	}
	ae := FromStatus(err)
	if apperr.KindOf(ae) != apperr.FailedPrecondition || apperr.ReasonOf(ae) != "ILLEGAL_TRANSITION" {
		t.Fatalf("round trip lost the reason: %v", ae)
	}

	fh.mode = "panic"
	if _, err = c.Check(context.Background(), &healthpb.HealthCheckRequest{}); status.Code(err) != codes.Internal || strings.Contains(err.Error(), "boom") {
		t.Fatalf("panic leaked or not mapped: %v", err)
	}
	fh.mode = "plain"
	if _, err = c.Check(context.Background(), &healthpb.HealthCheckRequest{}); status.Code(err) != codes.DeadlineExceeded {
		t.Fatalf("%v", err)
	}
	fh.mode = "db"
	if _, err = c.Check(context.Background(), &healthpb.HealthCheckRequest{}); status.Code(err) != codes.Internal ||
		status.Convert(err).Message() != "internal error" {
		t.Fatalf("internal cause leaked or not mapped: %v", err)
	}
	fh.mode = ""
	if _, err = c.Check(context.Background(), &healthpb.HealthCheckRequest{}); err != nil {
		t.Fatal(err)
	}

	var levels, reasons []string
	var causes []string
	for _, l := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		var m map[string]any
		_ = json.Unmarshal([]byte(l), &m)
		if m["msg"] == "rpc handled" {
			levels = append(levels, m["level"].(string))
			if r, ok := m["reason"].(string); ok {
				reasons = append(reasons, r)
			}
			if e, ok := m["error"].(string); ok {
				causes = append(causes, e)
			}
		}
	}
	if strings.Join(levels, ",") != "INFO,ERROR,WARN,ERROR,INFO" || strings.Join(reasons, ",") != "ILLEGAL_TRANSITION" {
		t.Fatalf("access log levels %v reasons %v\n%s", levels, reasons, buf.String())
	}
	if len(causes) != 4 || !strings.Contains(causes[3], "connection refused") {
		t.Fatalf("the access log lost the cause: %q", causes)
	}
}

func TestToStatusHidesInternals(t *testing.T) {
	err := ToStatus("trip.rh", apperr.Wrap(apperr.Unavailable, "", context.DeadlineExceeded))
	if status.Code(err) != codes.DeadlineExceeded {
		t.Fatal(err) // a context error anywhere in the chain keeps its code
	}
	if status.Code(ToStatus("x", apperr.New(apperr.NotFound, "TRIP_NOT_FOUND", ""))) != codes.NotFound {
		t.Fatal("not found")
	}
}

// A transport failure upstream reaches the caller's caller without hosts or ports.
func TestFromStatusUnavailableIsGeneric(t *testing.T) {
	up := status.Error(codes.Unavailable, `connection error: desc = "dial tcp 127.0.0.1:9500: connect: connection refused"`)
	err := FromStatus(up)
	if apperr.KindOf(err) != apperr.Unavailable || !errors.Is(err, up) {
		t.Fatalf("kind or cause lost: %v", err)
	}
	if msg := status.Convert(ToStatus("trip.rh", err)).Message(); strings.Contains(msg, "9500") {
		t.Fatalf("leaked: %q", msg)
	}
}
