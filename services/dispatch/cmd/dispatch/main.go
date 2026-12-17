// Command dispatch runs the dispatch service (dispatch TSD).
//
//	dispatch serve     gRPC API, region actors, job/ack/driver consumers, outbox relay, purge
//	dispatch migrate   apply the embedded schema migrations and exit
//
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
	"google.golang.org/grpc"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	dispatchv1 "github.com/h2a26/go/gen/rh/dispatch/v1"
	paramsv1 "github.com/h2a26/go/gen/rh/params/v1"
	"github.com/h2a26/go/internal/authn"
	"github.com/h2a26/go/internal/clock"
	"github.com/h2a26/go/internal/config"
	"github.com/h2a26/go/internal/driverstate"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/internal/kafkax"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/internal/outbox"
	"github.com/h2a26/go/internal/params"
	"github.com/h2a26/go/internal/pgdb"
	"github.com/h2a26/go/internal/rpcpolicy"
	"github.com/h2a26/go/internal/run"
	"github.com/h2a26/go/internal/valkeyx"
	"github.com/h2a26/go/services/dispatch/internal/adapters/events"
	"github.com/h2a26/go/services/dispatch/internal/adapters/grpcapi"
	"github.com/h2a26/go/services/dispatch/internal/adapters/locationclient"
	"github.com/h2a26/go/services/dispatch/internal/adapters/mapsclient"
	"github.com/h2a26/go/services/dispatch/internal/adapters/postgres"
	"github.com/h2a26/go/services/dispatch/internal/adapters/safetyclient"
	"github.com/h2a26/go/services/dispatch/internal/adapters/supplyclient"
	"github.com/h2a26/go/services/dispatch/internal/adapters/tripclient"
	"github.com/h2a26/go/services/dispatch/internal/adapters/valkey"
	"github.com/h2a26/go/services/dispatch/internal/app"
	"github.com/h2a26/go/services/dispatch/internal/domain"
	"github.com/h2a26/go/services/dispatch/migrations"
)

const service = "dispatch"

// version is set at build time: -ldflags "-X main.version=$(git describe)".
var version = "dev"

func main() {
	if len(os.Args) < 2 || !slices.Contains([]string{"serve", "migrate"}, os.Args[1]) {
		fmt.Fprintln(os.Stderr, "usage: dispatch serve|migrate")
		os.Exit(2)
	}
	ctx := context.Background()
	tel, err := obs.Setup(ctx, obs.ConfigFromEnv(service, version))
	if err != nil {
		fmt.Fprintln(os.Stderr, "telemetry:", err)
		os.Exit(1)
	}
	if os.Args[1] == "migrate" {
		err = migrate(ctx)
	} else {
		err = serve(ctx, tel)
	}
	if err != nil {
		slog.ErrorContext(ctx, "dispatch exited", obs.Err(err))
		_ = tel.Shutdown(context.WithoutCancel(ctx))
		os.Exit(1)
	}
	_ = tel.Shutdown(ctx)
}

type settings struct {
	env            string
	databaseURL    string
	grpcAddr       string
	adminAddr      string
	locationAddr   string
	tripAddr       string
	supplyAddr     string
	mapsAddr       string
	safetyAddr     string
	searchTimeout  time.Duration
	purgeEvery     time.Duration
	migrateOnStart bool
	kafka          kafkax.Config
	valkey         valkeyx.Config
}

func load() (settings, error) {
	e := config.FromOS()
	s := settings{
		env:          e.String("ENV", "local"),
		databaseURL:  e.Required("DISPATCH_DATABASE_URL"),
		grpcAddr:     e.String("DISPATCH_GRPC_ADDR", ":9600"),
		adminAddr:    e.String("DISPATCH_ADMIN_ADDR", ":9601"),
		locationAddr: e.String("DISPATCH_LOCATION_ADDR", "localhost:9400"),
		tripAddr:     e.String("DISPATCH_TRIP_ADDR", "localhost:9100"),
		supplyAddr:   e.String("DISPATCH_SUPPLY_ADDR", "localhost:9300"),
		mapsAddr:     e.String("DISPATCH_MAPS_ADDR", ""),
		// Mutual blocks (DSP-BR-06); empty matches without them.
		safetyAddr:    e.String("DISPATCH_SAFETY_ADDR", "localhost:9930"),
		searchTimeout: e.Duration("DISPATCH_SEARCH_TIMEOUT", domain.DefaultParams().SearchTimeout),
		purgeEvery:    e.Duration("DISPATCH_PURGE_EVERY", time.Hour),
		kafka:         kafkax.ConfigFromEnv(e, service),
		valkey:        valkeyx.ConfigFromEnv(e),
	}
	s.migrateOnStart = e.Bool("DISPATCH_MIGRATE_ON_START", s.env == "local")
	return s, e.Err()
}

func migrate(ctx context.Context) error {
	s, err := load()
	if err != nil {
		return err
	}
	pool, err := pgdb.Open(ctx, s.databaseURL, pgdb.Options{MaxConns: 2})
	if err != nil {
		return err
	}
	defer pool.Close()
	return pgdb.Migrate(ctx, pool, migrations.FS, ".")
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
		// Production needs the AWS phase (docs/06-delivery/hardening.md §3) and the
		// scoring weights from spike S-04.
		return errors.New("dispatch: only ENV=local is supported until the AWS phase (hardening.md §3)")
	}
	pool, err := pgdb.Open(ctx, s.databaseURL, pgdb.Options{})
	if err != nil {
		return err
	}
	closers := []func() error{func() error { pool.Close(); return nil }}
	fail := func(err error) error {
		for i := len(closers) - 1; i >= 0; i-- {
			_ = closers[i]()
		}
		return err
	}
	if s.migrateOnStart {
		if err := pgdb.Migrate(ctx, pool, migrations.FS, "."); err != nil {
			return fail(err)
		}
	}
	vk, err := valkeyx.Open(ctx, s.valkey)
	if err != nil {
		return fail(err)
	}
	closers = append(closers, func() error { vk.Close(); return nil })
	dial := func(addr string) (*grpc.ClientConn, error) {
		c, err := grpcx.Dial(addr, grpcx.ClientOptions{})
		if err == nil {
			closers = append(closers, c.Close)
		}
		return c, err
	}
	locConn, err := dial(s.locationAddr)
	if err != nil {
		return fail(err)
	}
	tripConn, err := dial(s.tripAddr)
	if err != nil {
		return fail(err)
	}
	supplyConn, err := dial(s.supplyAddr)
	if err != nil {
		return fail(err)
	}
	// Without maps, pickup ETAs are straight-line estimates.
	var mapsPort app.Maps
	if s.mapsAddr != "" {
		conn, err := dial(s.mapsAddr)
		if err != nil {
			return fail(err)
		}
		mapsPort = mapsclient.New(conn)
	}
	var blocks app.Blocks
	if s.safetyAddr != "" {
		conn, err := dial(s.safetyAddr)
		if err != nil {
			return fail(err)
		}
		blocks = safetyclient.New(conn)
	}
	producer, err := kafkax.NewProducer(ctx, s.kafka)
	if err != nil {
		return fail(err)
	}
	closers = append(closers, func() error { producer.Close(); return nil })

	store := postgres.Store{Pool: pool}
	// Parameter sets (ADR-0018): seeded from the code defaults, then changed only through
	// ops-bff with four-eyes approval.
	paramStore := &params.Store{Pool: pool, Service: service, Clock: clock.System{}, Emit: params.Outbox(service)}
	paramSet := params.Register(paramStore, params.Def[domain.Params]{Name: service, FourEyes: true,
		Default: domain.DefaultParams, Validate: params.Validator(domain.Params.Validate),
		Stamp:    func(p *domain.Params, v params.Version) { p.Version = v.Number },
		Override: s.override,
	})
	if err := paramStore.Start(ctx); err != nil {
		return fail(err)
	}
	svc := app.New(app.Deps{
		Store: store, Supply: locationclient.New(locConn), Locks: valkey.Locks{States: driverstate.Store{Client: vk}},
		Timeouts: valkey.Timeouts{Client: vk}, Trips: tripclient.New(tripConn), Drivers: supplyclient.New(supplyConn),
		Decisions: events.Decisions{Producer: producer, Source: service}, Maps: mapsPort, Blocks: blocks, Clock: clock.System{}, ParamSet: paramSet,
	})
	regions := svc.NewRegions()

	lc := run.New(0)
	lc.Go("params", paramStore.Run)
	admin, adminLn, err := lc.AdminServer(s.adminAddr)
	if err != nil {
		return fail(err)
	}
	lc.ReadyCheck(pool.Ping)
	lc.ReadyCheck(func(ctx context.Context) error { return vk.Do(ctx, vk.B().Ping().Build()).Error() })
	lc.Go("admin", func(context.Context) error { return admin.Serve(adminLn) })

	var stops []func(context.Context) error
	for _, c := range []struct {
		name    string
		opts    kafkax.ConsumerOptions
		handler kafkax.Handler
		extra   []kgo.Opt
	}{
		// The jobs topic's partitions are the regions this pod owns (ADR-0009).
		{"jobs", kafkax.ConsumerOptions{Group: "dispatch-jobs", Topics: []string{app.TopicJobs}, Name: "dispatch-jobs"},
			events.Jobs(svc, regions), events.Assignment(ctx, regions)},
		{"acks", kafkax.ConsumerOptions{Group: "dispatch-acks", Topics: []string{events.TopicAcks}, Name: "dispatch-acks", Quiet: true},
			events.Acks(svc), nil},
		{"drivers", kafkax.ConsumerOptions{Group: "dispatch-drivers", Topics: []string{events.TopicSupplyStatus}, Name: "dispatch-drivers"},
			events.Drivers(svc), nil},
	} {
		cons, err := kafkax.NewConsumer(ctx, s.kafka, c.opts, c.handler, c.extra...)
		if err != nil {
			return fail(err)
		}
		lc.Go("consumer "+c.name, cons.Run)
		stops = append(stops, cons.Stop)
	}
	relay := &outbox.Relay{Pool: pool, Producer: producer, Source: service}
	lc.Go("outbox-relay", relay.Run)

	jobsCtx, stopJobs := context.WithCancel(context.WithoutCancel(ctx))
	var jobs sync.WaitGroup
	jobs.Add(1)
	go func() {
		defer jobs.Done()
		_ = pgdb.Periodic(jobsCtx, pool, "dispatch:purge", s.purgeEvery, store.Purge)
	}()

	srv := grpcx.NewServer(grpcx.ServerOptions{Service: "dispatch.rh", Policy: rpcpolicy.For(service),
		Interceptors: authn.ServerInterceptors(config.FromOS(), "DISPATCH", nil, rpcpolicy.SubjectsFor(service)), Reflection: s.env == "local"})
	dispatchv1.RegisterDispatchServiceServer(srv.Server, &grpcapi.Server{App: svc})
	paramsv1.RegisterParamsServiceServer(srv.Server, &params.Server{Store: paramStore})
	srv.Health.SetServingStatus(dispatchv1.DispatchService_ServiceDesc.ServiceName, healthpb.HealthCheckResponse_SERVING)
	ln, err := net.Listen("tcp", s.grpcAddr)
	if err != nil {
		stopJobs()
		return fail(err)
	}
	lc.Go("grpc", func(context.Context) error { return srv.Serve(ln) })

	// Shutdown order (conventions §8). The region actors stop before the jobs consumer
	// leaves its group, so the next owner of a region never runs beside this one.
	lc.OnStop("stop regions", func(ctx context.Context) error { regions.StopAll(ctx); return nil })
	lc.OnStop("stop consuming", func(ctx context.Context) error {
		var errs []error
		for _, stop := range stops {
			errs = append(errs, stop(ctx))
		}
		return errors.Join(errs...)
	})
	lc.OnStop("drain rpcs", srv.Drain)
	lc.OnStop("stop jobs", func(context.Context) error { stopJobs(); jobs.Wait(); return nil })
	lc.OnStop("publish outbox", relay.Stop)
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

	slog.InfoContext(ctx, "dispatch serving", "grpc", s.grpcAddr, "admin", s.adminAddr, "params", paramSet.Value().Version,
		"search_timeout", s.searchTimeout.String())
	return lc.Run(ctx)
}

// override applies the local knobs that are set in the environment over every loaded
// parameter version (params.Def.Override); dispatch serves ENV=local only.
func (s settings) override(p *domain.Params) {
	if _, ok := os.LookupEnv("DISPATCH_SEARCH_TIMEOUT"); ok {
		p.SearchTimeout = s.searchTimeout
	}
}
