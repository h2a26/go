// Command trip runs the trip service (trip TSD).
//
//	trip serve     gRPC API, outbox relay and consumers
//	trip migrate   apply the embedded schema migrations and exit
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
	"time"

	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	paramsv1 "github.com/h2a26/go/gen/rh/params/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/authn"
	"github.com/h2a26/go/internal/clock"
	"github.com/h2a26/go/internal/config"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/internal/kafkax"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/internal/outbox"
	"github.com/h2a26/go/internal/params"
	"github.com/h2a26/go/internal/pgdb"
	"github.com/h2a26/go/internal/rpcpolicy"
	"github.com/h2a26/go/internal/run"
	"github.com/h2a26/go/services/trip/internal/adapters/actuals"
	"github.com/h2a26/go/services/trip/internal/adapters/devpricing"
	"github.com/h2a26/go/services/trip/internal/adapters/events"
	"github.com/h2a26/go/services/trip/internal/adapters/grpcapi"
	"github.com/h2a26/go/services/trip/internal/adapters/locationclient"
	"github.com/h2a26/go/services/trip/internal/adapters/mapsclient"
	"github.com/h2a26/go/services/trip/internal/adapters/postgres"
	"github.com/h2a26/go/services/trip/internal/adapters/pricingclient"
	"github.com/h2a26/go/services/trip/internal/app"
	"github.com/h2a26/go/services/trip/internal/domain"
	"github.com/h2a26/go/services/trip/migrations"
)

const service = "trip"

// version is set at build time: -ldflags "-X main.version=$(git describe)".
var version = "dev"

func main() {
	if len(os.Args) != 2 || (os.Args[1] != "serve" && os.Args[1] != "migrate") {
		fmt.Fprintln(os.Stderr, "usage: trip serve|migrate")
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
		slog.ErrorContext(ctx, "trip exited", obs.Err(err))
		_ = tel.Shutdown(context.WithoutCancel(ctx))
		os.Exit(1)
	}
}

type settings struct {
	env            string
	databaseURL    string
	grpcAddr       string
	adminAddr      string
	migrateOnStart bool
	kafka          kafkax.Config
	devRegions     int
	locationAddr   string
	pricingAddr    string
	mapsAddr       string
	quoteKeys      string
}

func load() (settings, error) {
	e := config.FromOS()
	s := settings{
		env:         e.String("ENV", "local"),
		databaseURL: e.Required("TRIP_DATABASE_URL"),
		grpcAddr:    e.String("TRIP_GRPC_ADDR", ":9100"),
		adminAddr:   e.String("TRIP_ADMIN_ADDR", ":9101"),
		kafka:       kafkax.ConfigFromEnv(e, service),
		devRegions:  e.Int("TRIP_DEV_REGIONS", 6),
		// Empty: no geofence check, every arrival is ARRIVAL_UNVERIFIED (trip TSD §5.5).
		locationAddr: e.String("TRIP_LOCATION_ADDR", ""),
		// Empty: the devpricing stand-in prices every quote as a fixed ride.
		pricingAddr: e.String("TRIP_PRICING_ADDR", ""),
		mapsAddr:    e.String("TRIP_MAPS_ADDR", ""),
		quoteKeys:   e.String("TRIP_QUOTE_KEYS", ""),
	}
	s.migrateOnStart = e.Bool("TRIP_MIGRATE_ON_START", s.env == "local")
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
		// Production needs the AWS phase (docs/06-delivery/hardening.md §3): mesh
		// certificates from the CA, secrets from KMS, and the deployment itself.
		return errors.New("trip: only ENV=local is supported until the AWS phase (hardening.md §3)")
	}
	pool, err := pgdb.Open(ctx, s.databaseURL, pgdb.Options{})
	if err != nil {
		return err
	}
	if s.migrateOnStart {
		if err := pgdb.Migrate(ctx, pool, migrations.FS, "."); err != nil {
			pool.Close()
			return err
		}
	}
	store := postgres.Store{Pool: pool}
	if err := store.EnsurePartitions(ctx); err != nil {
		pool.Close()
		return err
	}
	producer, err := kafkax.NewProducer(ctx, s.kafka)
	if err != nil {
		pool.Close()
		return err
	}

	clk := clock.System{}
	fares := &postgres.FareListener{Pool: pool}
	deps := app.Deps{Store: store, Waiter: fares, Clock: clk}
	// Parameter sets (ADR-0018): seeded from the code defaults, then changed only through
	// ops-bff with four-eyes approval.
	paramStore := &params.Store{Pool: pool, Service: service, Clock: clk, Emit: params.Outbox(service)}
	deps.ParamSet = params.Register(paramStore, params.Def[domain.Params]{Name: service, FourEyes: true,
		Default: domain.DefaultParams, Validate: params.Validator(domain.Params.Validate),
		Stamp: func(p *domain.Params, v params.Version) { p.Version, p.Ref = int(v.Number), v.Ref },
	})
	if err := paramStore.Start(ctx); err != nil {
		producer.Close()
		pool.Close()
		return err
	}
	var pricing *pricingclient.Client
	if s.pricingAddr == "" {
		prices := devpricing.Pricing{Clock: clk, Regions: s.devRegions}
		deps.Quotes, deps.Fees, deps.Fares = prices, prices, prices
	} else {
		conn, err := grpcx.Dial(s.pricingAddr, grpcx.ClientOptions{})
		if err != nil {
			producer.Close()
			pool.Close()
			return err
		}
		defer conn.Close()
		if pricing, err = pricingclient.New(conn, clk, s.quoteKeys); err != nil {
			producer.Close()
			pool.Close()
			return err
		}
		deps.Quotes, deps.Fees, deps.Fares = pricing, pricing, pricing
	}
	if s.locationAddr != "" {
		conn, err := grpcx.Dial(s.locationAddr, grpcx.ClientOptions{})
		if err != nil {
			producer.Close()
			pool.Close()
			return err
		}
		defer conn.Close()
		loc := locationclient.New(conn)
		deps.Positions, deps.Paths = loc, loc
		if s.mapsAddr != "" {
			mconn, err := grpcx.Dial(s.mapsAddr, grpcx.ClientOptions{})
			if err != nil {
				producer.Close()
				pool.Close()
				return err
			}
			defer mconn.Close()
			// Fares from the map-matched trace; needs location for the trace.
			deps.Actuals = actuals.New(conn, mconn)
			mc := mapsclient.New(mconn)
			deps.Routes, deps.Places = mc, mc
		}
	}
	svc := app.New(deps)

	consumer, err := kafkax.NewConsumer(ctx, s.kafka, kafkax.ConsumerOptions{
		Group: "trip-dispatch-outcomes", Topics: []string{events.TopicOfferLifecycle}, Name: service,
	}, events.DispatchOutcomes(svc))
	if err != nil {
		producer.Close()
		pool.Close()
		return err
	}
	fareConsumer, err := kafkax.NewConsumer(ctx, s.kafka, kafkax.ConsumerOptions{
		Group: "trip-fare", Topics: []string{events.TopicLifecycle}, Name: service,
	}, events.FareFinaliser(svc))
	if err != nil {
		producer.Close()
		pool.Close()
		return err
	}
	blockConsumer, err := kafkax.NewConsumer(ctx, s.kafka, kafkax.ConsumerOptions{
		Group: "trip-payment-blocks", Topics: []string{events.TopicAccountStatus}, Name: service,
	}, events.PaymentBlocks(svc))
	if err != nil {
		producer.Close()
		pool.Close()
		return err
	}

	srv := grpcx.NewServer(grpcx.ServerOptions{Service: "trip.rh", Policy: rpcpolicy.For(service),
		Interceptors: authn.ServerInterceptors(config.FromOS(), "TRIP", nil, rpcpolicy.SubjectsFor(service)), Reflection: s.env == "local"})
	tripv1.RegisterTripServiceServer(srv.Server, &grpcapi.Server{App: svc})
	paramsv1.RegisterParamsServiceServer(srv.Server, &params.Server{Store: paramStore})
	srv.Health.SetServingStatus(tripv1.TripService_ServiceDesc.ServiceName, healthpb.HealthCheckResponse_SERVING)
	ln, err := net.Listen("tcp", s.grpcAddr)
	if err != nil {
		return err
	}

	lc := run.New(0)
	lc.Go("params", paramStore.Run)
	admin, adminLn, err := lc.AdminServer(s.adminAddr)
	if err != nil {
		return err
	}
	lc.ReadyCheck(pool.Ping)
	lc.Go("grpc", func(context.Context) error { return srv.Serve(ln) })
	lc.Go("admin", func(context.Context) error { return admin.Serve(adminLn) })
	lc.Go("consumer", consumer.Run)
	lc.Go("fare-consumer", fareConsumer.Run)
	lc.Go("payment-blocks-consumer", blockConsumer.Run)
	lc.Go("fare-listener", fares.Run)
	lc.Go("fare-sweeper", func(ctx context.Context) error {
		return pgdb.Periodic(ctx, pool, "fare-sweeper", time.Minute, func(ctx context.Context) error {
			n, err := svc.SweepPendingFares(ctx)
			if n > 0 {
				slog.WarnContext(ctx, "pending fares settled at the upfront fare", "trips", n)
			}
			return err
		})
	})
	lc.Go("search-sweeper", func(ctx context.Context) error {
		return pgdb.Periodic(ctx, pool, "search-sweeper", time.Minute, func(ctx context.Context) error {
			n, err := svc.SweepLostSearches(ctx)
			if n > 0 {
				slog.WarnContext(ctx, "searches ended that dispatch never answered", "trips", n)
			}
			return err
		})
	})
	relay := &outbox.Relay{Pool: pool, Producer: producer, Source: service}
	lc.Go("outbox-relay", relay.Run)
	lc.Go("partitions", daily(store.EnsurePartitions))
	if pricing != nil {
		lc.Go("quote-keys", func(ctx context.Context) error {
			t := time.NewTicker(5 * time.Minute)
			defer t.Stop()
			for {
				if err := pricing.RefreshKeys(ctx); err != nil && ctx.Err() == nil {
					slog.WarnContext(ctx, "quote keys not refreshed; using the cached and configured ones", obs.Err(err))
				}
				select {
				case <-ctx.Done():
					return nil
				case <-t.C:
				}
			}
		})
	}

	// Shutdown order (conventions §8): readiness already fails when Run starts stopping.
	lc.OnStop("stop consuming", consumer.Stop)
	lc.OnStop("stop fare consumer", fareConsumer.Stop)
	lc.OnStop("stop payment-blocks consumer", blockConsumer.Stop)
	lc.OnStop("drain rpcs", srv.Drain)
	lc.OnStop("publish outbox", relay.Stop)
	lc.OnStop("flush producer", func(ctx context.Context) error { defer producer.Close(); return producer.Flush(ctx) })
	lc.OnStop("close pool", func(context.Context) error { pool.Close(); return nil })
	lc.OnStop("admin", admin.Shutdown)
	lc.OnStop("flush telemetry", tel.Shutdown)

	slog.InfoContext(ctx, "trip serving", "grpc", s.grpcAddr, "admin", s.adminAddr, "pricing", s.pricingAddr != "")
	return lc.Run(ctx)
}

// daily runs fn once a day until ctx ends; failures are logged and retried next day.
func daily(fn func(context.Context) error) func(context.Context) error {
	return func(ctx context.Context) error {
		t := time.NewTicker(24 * time.Hour)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-t.C:
				if err := fn(ctx); err != nil {
					slog.ErrorContext(ctx, "ensure trip partitions failed", obs.Err(err))
				}
			}
		}
	}
}
