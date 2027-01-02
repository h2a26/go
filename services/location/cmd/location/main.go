// Command location runs the location service (location TSD). One binary, two
// deployments so query latency is isolated from ingest load (TSD §1):
//
//	location serve   LOCATION_ROLES=ingest   geo indexer, trace recorder and rider tracking,
//	                                         state applier, reconciler, supply sampler
//	location serve   LOCATION_ROLES=query    the gRPC query API and viewport builder
//
// Locally the default is both roles in one process. Location has no database: its state
// is valkey-geo, rebuilt from pings and the reconciler after a loss (TSD §5.8).
// Configuration is environment variables (deploy/local/.env.example lists them).
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	locationv1 "github.com/h2a26/go/gen/rh/location/v1"
	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	"github.com/h2a26/go/internal/clock"
	"github.com/h2a26/go/internal/config"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/internal/kafkax"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/internal/rpcpolicy"
	"github.com/h2a26/go/internal/run"
	"github.com/h2a26/go/internal/svctypes"
	"github.com/h2a26/go/internal/valkeyx"
	"github.com/h2a26/go/services/location/internal/adapters/clients"
	"github.com/h2a26/go/services/location/internal/adapters/events"
	"github.com/h2a26/go/services/location/internal/adapters/geostore"
	"github.com/h2a26/go/services/location/internal/adapters/grpcapi"
	"github.com/h2a26/go/services/location/internal/app"
	"github.com/h2a26/go/services/location/internal/domain"
)

const service = "location"

// version is set at build time: -ldflags "-X main.version=$(git describe)".
var version = "dev"

func main() {
	if len(os.Args) != 2 || os.Args[1] != "serve" {
		fmt.Fprintln(os.Stderr, "usage: location serve")
		os.Exit(2)
	}
	ctx := context.Background()
	tel, err := obs.Setup(ctx, obs.ConfigFromEnv(service, version))
	if err != nil {
		fmt.Fprintln(os.Stderr, "telemetry:", err)
		os.Exit(1)
	}
	if err := serve(ctx, tel); err != nil {
		slog.ErrorContext(ctx, "location exited", obs.Err(err))
		_ = tel.Shutdown(context.WithoutCancel(ctx))
		os.Exit(1)
	}
}

type settings struct {
	env         string
	roles       []string
	grpcAddr    string
	adminAddr   string
	tripAddr    string
	supplyAddr  string
	pricingAddr string
	sampleEvery time.Duration
	sweepEvery  time.Duration
	kafka       kafkax.Config
	valkey      valkeyx.Config
}

func load() (settings, error) {
	e := config.FromOS()
	s := settings{
		env:         e.String("ENV", "local"),
		roles:       e.List("LOCATION_ROLES", []string{"ingest", "query"}),
		grpcAddr:    e.String("LOCATION_GRPC_ADDR", ":9400"),
		adminAddr:   e.String("LOCATION_ADMIN_ADDR", ":9401"),
		tripAddr:    e.String("LOCATION_TRIP_ADDR", "localhost:9100"),
		supplyAddr:  e.String("LOCATION_SUPPLY_ADDR", "localhost:9300"),
		pricingAddr: e.String("LOCATION_PRICING_ADDR", "localhost:9500"),
		sampleEvery: e.Duration("LOCATION_SAMPLE_EVERY", 30*time.Second),
		sweepEvery:  e.Duration("LOCATION_SWEEP_EVERY", 5*time.Minute),
		kafka:       kafkax.ConfigFromEnv(e, service),
		valkey:      valkeyx.ConfigFromEnv(e),
	}
	for _, r := range s.roles {
		if r != "ingest" && r != "query" {
			return s, fmt.Errorf("location: unknown role %q in LOCATION_ROLES", r)
		}
	}
	return s, e.Err()
}

func serve(ctx context.Context, tel *obs.Telemetry) error {
	if err := grpcx.SetupMesh(service); err != nil {
		return err
	}
	kafkax.UseProducers(rpcpolicy.EventProducers)
	s, err := load()
	if err != nil {
		return err
	}
	if s.env != "local" {
		// Traces are not archived yet: they are gone 24 h after the last point (TSD §12).
		return errors.New("location: only ENV=local is supported")
	}
	ingest, query := slices.Contains(s.roles, "ingest"), slices.Contains(s.roles, "query")
	vk, err := valkeyx.Open(ctx, s.valkey)
	if err != nil {
		return err
	}
	store := geostore.Store{Client: vk}
	params := domain.DefaultParams()
	deps := app.Deps{Index: store, Trips: store, Traces: store, Queue: store, Viewports: store, Samples: store,
		Clock: clock.System{}, Params: params}

	// Clients opened so far, closed in reverse on a start-up error.
	closers := []func() error{func() error { vk.Close(); return nil }}
	fail := func(err error) error {
		for i := len(closers) - 1; i >= 0; i-- {
			_ = closers[i]()
		}
		return err
	}

	// The service type registry is pricing's (ADR-0020 r2): read at start and polled; the
	// launch registry stands in while pricing cannot be reached.
	pricingConn, err := grpcx.Dial(s.pricingAddr, grpcx.ClientOptions{})
	if err != nil {
		return fail(err)
	}
	closers = append(closers, pricingConn.Close)
	deps.Types = svctypes.NewReader(svctypes.FromPricing(pricingv1.NewPricingServiceClient(pricingConn)))
	rctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	if err := deps.Types.Refresh(rctx); err != nil {
		slog.WarnContext(ctx, "service type registry not read; starting from the launch registry", obs.Err(err))
	}
	cancel()

	lc := run.New(0)
	lc.Go("service types", deps.Types.Run)
	admin, adminLn, err := lc.AdminServer(s.adminAddr)
	if err != nil {
		return fail(err)
	}
	lc.ReadyCheck(func(ctx context.Context) error { return vk.Do(ctx, vk.B().Ping().Build()).Error() })
	lc.Go("admin", func(context.Context) error { return admin.Serve(adminLn) })

	var stops []func(context.Context) error // ingest consumers, stopped first
	var producer *kgo.Client
	stopJobs := func() {}
	var jobs sync.WaitGroup

	if ingest {
		tripConn, err := grpcx.Dial(s.tripAddr, grpcx.ClientOptions{})
		if err != nil {
			return fail(err)
		}
		closers = append(closers, tripConn.Close)
		supplyConn, err := grpcx.Dial(s.supplyAddr, grpcx.ClientOptions{})
		if err != nil {
			return fail(err)
		}
		closers = append(closers, supplyConn.Close)
		if producer, err = kafkax.NewProducer(ctx, s.kafka); err != nil {
			return fail(err)
		}
		closers = append(closers, func() error { producer.Close(); return nil })
		deps.TripSvc, deps.Supply = clients.NewTrip(tripConn), clients.NewSupply(supplyConn)
		deps.Outbound = &events.Outbound{Producer: producer, Source: service}
	}
	svc := app.New(deps)

	if ingest {
		consumers := []struct {
			name    string
			opts    kafkax.ConsumerOptions
			handler kafkax.Handler
		}{
			{"indexer", kafkax.ConsumerOptions{Group: "loc-indexer", Topics: []string{events.TopicPings}, Name: "location-indexer", Quiet: true, Attempts: 5}, events.Indexer(svc)},
			{"trace", kafkax.ConsumerOptions{Group: "loc-trace", Topics: []string{events.TopicPings}, Name: "location-trace", Quiet: true, Attempts: 5}, events.Tracer(svc)},
			{"state", kafkax.ConsumerOptions{Group: "loc-state", Topics: []string{events.TopicTripLifecycle, events.TopicSupplyStatus}, Name: service}, events.State(svc)},
		}
		for _, c := range consumers {
			cons, err := kafkax.NewConsumer(ctx, s.kafka, c.opts, c.handler)
			if err != nil {
				return fail(err)
			}
			lc.Go("consumer "+c.name, cons.Run)
			stops = append(stops, cons.Stop)
		}
		reco := &geostore.RecoWorker{Store: store, Handle: func(ctx context.Context, id string) error { _, err := svc.Reconcile(ctx, id); return err }}
		var jobsCtx context.Context
		jobsCtx, stopJobs = context.WithCancel(context.WithoutCancel(ctx))
		job := func(fn func(context.Context) error) {
			jobs.Add(1)
			go func() { defer jobs.Done(); _ = fn(jobsCtx) }()
		}
		job(reco.Run)
		job(func(ctx context.Context) error {
			return valkeyx.Periodic(ctx, vk, "location:supply-sampler", s.sampleEvery, func(ctx context.Context) error {
				_, err := svc.SampleSupply(ctx)
				return err
			})
		})
		job(func(ctx context.Context) error {
			return valkeyx.Periodic(ctx, vk, "location:reconcile-sweep", s.sweepEvery, func(ctx context.Context) error {
				_, err := svc.SweepActive(ctx)
				return err
			})
		})
	}

	var srv *grpcx.Server
	if query {
		srv = grpcx.NewServer(grpcx.ServerOptions{Service: "location.rh", Policy: rpcpolicy.For(service), Reflection: s.env == "local"})
		locationv1.RegisterLocationServiceServer(srv.Server, &grpcapi.Server{App: svc, Params: params})
		srv.Health.SetServingStatus(locationv1.LocationService_ServiceDesc.ServiceName, healthpb.HealthCheckResponse_SERVING)
		ln, err := net.Listen("tcp", s.grpcAddr)
		if err != nil {
			stopJobs()
			return fail(err)
		}
		lc.Go("grpc", func(context.Context) error { return srv.Serve(ln) })
	}

	// Shutdown order (conventions §8).
	lc.OnStop("stop consuming", func(ctx context.Context) error {
		var errs []error
		for _, stop := range stops {
			errs = append(errs, stop(ctx))
		}
		return errors.Join(errs...)
	})
	if srv != nil {
		lc.OnStop("drain rpcs", srv.Drain)
	}
	lc.OnStop("stop jobs", func(context.Context) error { stopJobs(); jobs.Wait(); return nil })
	if producer != nil {
		lc.OnStop("flush producer", producer.Flush) // closed with the clients
	}
	lc.OnStop("close clients", func(context.Context) error {
		var errs []error
		for _, c := range closers {
			errs = append(errs, c())
		}
		return errors.Join(errs...)
	})
	lc.OnStop("admin", admin.Shutdown)
	lc.OnStop("flush telemetry", tel.Shutdown)

	slog.InfoContext(ctx, "location serving", "roles", s.roles, "grpc", s.grpcAddr, "admin", s.adminAddr)
	return lc.Run(ctx)
}
