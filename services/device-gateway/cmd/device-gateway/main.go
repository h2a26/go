// Command device-gateway terminates the apps' long-lived connections (device-gateway TSD):
// Connect over HTTP/3 with HTTP/2 fallback on one port for the apps, and an internal gRPC API
// for push-router and the other gateway pods.
//
//	device-gateway serve
//
// Configuration is environment variables (deploy/local/.env.example lists them).
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"time"

	"google.golang.org/grpc"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
	dispatchv1 "github.com/h2a26/go/gen/rh/dispatch/v1"
	driversupplyv1 "github.com/h2a26/go/gen/rh/driversupply/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/authn"
	"github.com/h2a26/go/internal/clock"
	"github.com/h2a26/go/internal/config"
	"github.com/h2a26/go/internal/edge"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/internal/kafkax"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/internal/rpcpolicy"
	"github.com/h2a26/go/internal/run"
	"github.com/h2a26/go/internal/valkeyx"
	"github.com/h2a26/go/services/device-gateway/internal/adapters"
	"github.com/h2a26/go/services/device-gateway/internal/deviceapi"
	"github.com/h2a26/go/services/device-gateway/internal/hub"
	"github.com/h2a26/go/services/device-gateway/internal/internalapi"
	"github.com/h2a26/go/services/device-gateway/internal/transport"
)

const service = "device-gateway"

// version is set at build time: -ldflags "-X main.version=$(git describe)".
var version = "dev"

func main() {
	if len(os.Args) < 2 || os.Args[1] != "serve" {
		fmt.Fprintln(os.Stderr, "usage: device-gateway serve")
		os.Exit(2)
	}
	ctx := context.Background()
	tel, err := obs.Setup(ctx, obs.ConfigFromEnv(service, version))
	if err != nil {
		fmt.Fprintln(os.Stderr, "telemetry:", err)
		os.Exit(1)
	}
	if err = serve(ctx, tel); err != nil {
		slog.ErrorContext(ctx, "device-gateway exited", obs.Err(err))
		_ = tel.Shutdown(context.WithoutCancel(ctx))
		os.Exit(1)
	}
	_ = tel.Shutdown(ctx)
}

type settings struct {
	env          string
	addr         string // apps: UDP (HTTP/3) and TCP (HTTP/2)
	internalAddr string // push-router and peer pods
	adminAddr    string
	podAddr      string // how other services reach internalAddr; registered in conn:{user}
	tokenIssuer  string
	jwksURL      string
	tlsCert      string
	tlsKey       string
	quicServerID string
	drainSpread  time.Duration
	drainWait    time.Duration
	tripAddr     string
	dispatchAddr string
	supplyAddr   string
	kafka        kafkax.Config
	valkey       valkeyx.Config
}

func load() (settings, error) {
	e := config.FromOS()
	s := settings{
		env:          e.String("ENV", "local"),
		addr:         e.String("GATEWAY_ADDR", ":9700"),
		adminAddr:    e.String("GATEWAY_ADMIN_ADDR", ":9701"),
		internalAddr: e.String("GATEWAY_INTERNAL_ADDR", ":9702"),
		podAddr:      e.String("GATEWAY_POD_ADDR", "localhost:9702"),
		tokenIssuer:  e.String("GATEWAY_TOKEN_ISSUER", "http://localhost:9202"),
		tlsCert:      e.String("GATEWAY_TLS_CERT", ""),
		tlsKey:       e.String("GATEWAY_TLS_KEY", ""),
		quicServerID: e.String("AWS_LBC_QUIC_SERVER_ID", ""),
		drainSpread:  e.Duration("GATEWAY_DRAIN_SPREAD", 60*time.Second),
		drainWait:    e.Duration("GATEWAY_DRAIN_WAIT", 75*time.Second),
		tripAddr:     e.String("GATEWAY_TRIP_ADDR", "localhost:9100"),
		dispatchAddr: e.String("GATEWAY_DISPATCH_ADDR", "localhost:9600"),
		supplyAddr:   e.String("GATEWAY_SUPPLY_ADDR", "localhost:9300"),
		kafka:        kafkax.ConfigFromEnv(e, service),
		valkey:       valkeyx.ConfigFromEnv(e),
	}
	s.jwksURL = e.String("GATEWAY_JWKS_URL", s.tokenIssuer+"/.well-known/jwks.json")
	return s, e.Err()
}

func tlsConfig(s settings) (*tls.Config, error) {
	if s.tlsCert != "" || s.tlsKey != "" {
		c, err := tls.LoadX509KeyPair(s.tlsCert, s.tlsKey)
		if err != nil {
			return nil, err
		}
		return &tls.Config{Certificates: []tls.Certificate{c}, MinVersion: tls.VersionTLS13}, nil
	}
	if s.env != "local" {
		return nil, errors.New("device-gateway: GATEWAY_TLS_CERT and GATEWAY_TLS_KEY are required outside ENV=local")
	}
	c, _, err := transport.SelfSigned("localhost", "127.0.0.1", "::1")
	return c, err
}

func serve(ctx context.Context, tel *obs.Telemetry) error {
	if err := grpcx.SetupMesh(service); err != nil {
		return err
	}
	s, err := load()
	if err != nil {
		return err
	}
	if s.env != "local" {
		// Break-glass mode and the per-address limits for QUIC are not built (TSD §10).
		return errors.New("device-gateway: only ENV=local is supported")
	}
	tlsConf, err := tlsConfig(s)
	if err != nil {
		return err
	}
	var closers []func() error
	fail := func(err error) error {
		for i := len(closers) - 1; i >= 0; i-- {
			_ = closers[i]()
		}
		return err
	}
	vk, err := valkeyx.Open(ctx, s.valkey)
	if err != nil {
		return err
	}
	closers = append(closers, func() error { vk.Close(); return nil })
	dial := func(addr string) (*grpc.ClientConn, error) {
		c, err := grpcx.Dial(addr, grpcx.ClientOptions{})
		if err == nil {
			closers = append(closers, c.Close)
		}
		return c, err
	}
	tripConn, err := dial(s.tripAddr)
	if err != nil {
		return fail(err)
	}
	dispatchConn, err := dial(s.dispatchAddr)
	if err != nil {
		return fail(err)
	}
	supplyConn, err := dial(s.supplyAddr)
	if err != nil {
		return fail(err)
	}
	producer, err := kafkax.NewProducer(ctx, s.kafka)
	if err != nil {
		return fail(err)
	}
	closers = append(closers, func() error { producer.Close(); return nil })
	peers := &adapters.Peers{}
	closers = append(closers, peers.Close)

	h := hub.New()
	pub := adapters.Producer{Client: producer, Source: service}
	api := deviceapi.New(deviceapi.Config{Pod: s.podAddr, Clock: clock.System{}, Limits: deviceapi.DefaultLimits()}, deviceapi.Deps{
		Verifier: &authn.Verifier{Issuer: s.tokenIssuer, Keys: &authn.KeySet{URL: s.jwksURL}, Deny: authn.ValkeyDeny{Client: vk}},
		Edge:     edge.Store{Client: vk}, Hub: h, Pings: pub, Acks: pub, Peers: peers,
		Views: adapters.Views{Trips: tripv1.NewTripServiceClient(tripConn), Offers: dispatchv1.NewDispatchServiceClient(dispatchConn),
			Supply: driversupplyv1.NewDriverSupplyServiceClient(supplyConn)},
	})

	lc := run.New(s.drainWait + 5*time.Second)
	admin, adminLn, err := lc.AdminServer(s.adminAddr)
	if err != nil {
		return fail(err)
	}
	lc.ReadyCheck(func(ctx context.Context) error { return vk.Do(ctx, vk.B().Ping().Build()).Error() })
	lc.Go("admin", func(context.Context) error { return admin.Serve(adminLn) })
	lc.Go("revocations", func(ctx context.Context) error { return adapters.Revocations(ctx, s.kafka, h) })
	lc.Go("sweep", func(ctx context.Context) error {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-t.C:
				api.Sweep()
			}
		}
	})

	internal := grpcx.NewServer(grpcx.ServerOptions{Service: "device-gateway.rh", Policy: rpcpolicy.For(service), Reflection: s.env == "local"})
	devicev1.RegisterGatewayInternalServiceServer(internal.Server, &internalapi.Server{Hub: h, Observer: api})
	internal.Health.SetServingStatus(devicev1.GatewayInternalService_ServiceDesc.ServiceName, healthpb.HealthCheckResponse_SERVING)
	iln, err := net.Listen("tcp", s.internalAddr)
	if err != nil {
		return fail(err)
	}
	lc.Go("internal grpc", func(context.Context) error { return internal.Serve(iln) })

	mux := http.NewServeMux()
	mux.Handle(api.Handler())
	edgeSrv, err := transport.Listen(transport.Options{Addr: s.addr, TLS: tlsConf, ServerID: s.quicServerID}, mux)
	if err != nil {
		return fail(err)
	}

	// Shutdown (gateway TSD §3.6): every stream gets UNAVAILABLE with a reconnect hint spread
	// over drainSpread, so the fleet reconnects to other pods gradually; then the listeners
	// stop, and frames push-router still sends here are refused (it falls back to the inbox).
	lc.OnStop("drain streams", func(ctx context.Context) error {
		n := h.Drain(s.drainSpread)
		slog.InfoContext(ctx, "draining streams", "streams", n, "spread", s.drainSpread.String())
		wait, cancel := context.WithTimeout(ctx, s.drainWait)
		defer cancel()
		for h.Len() > 0 && wait.Err() == nil {
			time.Sleep(100 * time.Millisecond)
		}
		return nil
	})
	lc.OnStop("stop listeners", edgeSrv.Shutdown)
	lc.OnStop("drain internal rpcs", internal.Drain)
	lc.OnStop("flush producer", producer.Flush)
	lc.OnStop("close clients", func(context.Context) error {
		var errs []error
		for i := len(closers) - 1; i >= 0; i-- {
			errs = append(errs, closers[i]())
		}
		return errors.Join(errs...)
	})
	lc.OnStop("admin", admin.Shutdown)
	lc.OnStop("flush telemetry", tel.Shutdown)

	slog.InfoContext(ctx, "device-gateway serving", "addr", edgeSrv.Addr, "internal", s.internalAddr, "pod", s.podAddr,
		"admin", s.adminAddr)
	return lc.Run(ctx)
}
