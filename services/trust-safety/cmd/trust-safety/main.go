// Command trust-safety runs the trust and safety service (trust-safety TSD), slice T1:
// SOS, share links, safety cases and the GO_ONLINE risk check.
//
//	trust-safety serve     gRPC API, consumers, the SLA escalation job and the outbox relay
//	trust-safety migrate   apply the embedded schema migrations and exit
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

	locationv1 "github.com/h2a26/go/gen/rh/location/v1"
	paramsv1 "github.com/h2a26/go/gen/rh/params/v1"
	safetyv1 "github.com/h2a26/go/gen/rh/safety/v1"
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
	"github.com/h2a26/go/internal/valkeyx"
	"github.com/h2a26/go/services/trust-safety/internal/app"
	"github.com/h2a26/go/services/trust-safety/internal/blockcache"
	"github.com/h2a26/go/services/trust-safety/internal/cellspeed"
	"github.com/h2a26/go/services/trust-safety/internal/domain"
	"github.com/h2a26/go/services/trust-safety/internal/events"
	"github.com/h2a26/go/services/trust-safety/internal/evidencesrc"
	"github.com/h2a26/go/services/trust-safety/internal/grpcapi"
	"github.com/h2a26/go/services/trust-safety/internal/integrity"
	"github.com/h2a26/go/services/trust-safety/internal/objects"
	"github.com/h2a26/go/services/trust-safety/internal/pager"
	"github.com/h2a26/go/services/trust-safety/internal/ridecheck"
	"github.com/h2a26/go/services/trust-safety/internal/store"
	"github.com/h2a26/go/services/trust-safety/internal/tripclient"
	"github.com/h2a26/go/services/trust-safety/migrations"
)

const service = "trust-safety"

// version is set at build time: -ldflags "-X main.version=$(git describe)".
var version = "dev"

func main() {
	if len(os.Args) != 2 || (os.Args[1] != "serve" && os.Args[1] != "migrate") {
		fmt.Fprintln(os.Stderr, "usage: trust-safety serve|migrate")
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
		slog.ErrorContext(ctx, "trust-safety exited", obs.Err(err))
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
	tripAddr       string
	locationAddr   string
	slaEvery       time.Duration
	evidenceEvery  time.Duration
	retentionEvery time.Duration
	valkey         valkeyx.Config
	sweepEvery     time.Duration
}

func load() (settings, error) {
	e := config.FromOS()
	s := settings{
		env:         e.String("ENV", "local"),
		databaseURL: e.Required("TRUST_SAFETY_DATABASE_URL"),
		grpcAddr:    e.String("TRUST_SAFETY_GRPC_ADDR", ":9930"),
		adminAddr:   e.String("TRUST_SAFETY_ADMIN_ADDR", ":9931"),
		kafka:       kafkax.ConfigFromEnv(e, service),
		tripAddr:    e.String("TRUST_SAFETY_TRIP_ADDR", "localhost:9100"),
		// How often acknowledgement breaches are looked for (TSD §5.6).
		slaEvery: e.Duration("TRUST_SAFETY_SLA_EVERY", 10*time.Second),
		// Evidence captures and the retention purge (TSD §5.7, §13.4).
		locationAddr:   e.String("TRUST_SAFETY_LOCATION_ADDR", "localhost:9400"),
		evidenceEvery:  e.Duration("TRUST_SAFETY_EVIDENCE_EVERY", 10*time.Second),
		retentionEvery: e.Duration("TRUST_SAFETY_RETENTION_EVERY", 24*time.Hour),
		// Ride check (TSD §5.3, §13.6): cell speeds, and the sweep of unanswered checks.
		valkey:     valkeyx.ConfigFromEnv(e),
		sweepEvery: e.Duration("TRUST_SAFETY_RIDECHECK_SWEEP_EVERY", 5*time.Second),
	}
	s.migrateOnStart = e.Bool("TRUST_SAFETY_MIGRATE_ON_START", s.env == "local")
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
		// The pager and the evidence object store are local stand-ins, and blocks and fraud
		// rules are not built (TSD §13.1).
		return errors.New("trust-safety: only ENV=local is supported")
	}
	pool, err := pgdb.Open(ctx, s.databaseURL, pgdb.Options{})
	if err != nil {
		return err
	}
	defer pool.Close()
	if s.migrateOnStart {
		if err := pgdb.Migrate(ctx, pool, migrations.FS, "."); err != nil {
			return err
		}
	}
	tripConn, err := grpcx.Dial(s.tripAddr, grpcx.ClientOptions{})
	if err != nil {
		return err
	}
	defer tripConn.Close()
	locationConn, err := grpcx.Dial(s.locationAddr, grpcx.ClientOptions{})
	if err != nil {
		return err
	}
	defer locationConn.Close()
	producer, err := kafkax.NewProducer(ctx, s.kafka)
	if err != nil {
		return err
	}

	// SAF-P-01..08 (ADR-0018); not four-eyes (the risk rule set in T5 is).
	paramStore := &params.Store{Pool: pool, Service: service, Clock: clock.System{}, Emit: params.Outbox(service)}
	paramSet := params.Register(paramStore, params.Def[domain.Params]{Name: service, Default: domain.DefaultParams,
		Validate: params.Validator(domain.Params.Validate), Stamp: func(p *domain.Params, v params.Version) { p.Ref = v.Ref }})
	// The risk rule set (SAF-P-11..13, TSD §13.10) is four-eyes.
	ruleSet := params.Register(paramStore, params.Def[domain.RiskRules]{Name: service + ".risk_rules", FourEyes: true,
		Default: domain.DefaultRiskRules, Validate: params.Validator(domain.RiskRules.Validate),
		Stamp: func(r *domain.RiskRules, v params.Version) { r.Ref = v.Ref }})
	if err := paramStore.Start(ctx); err != nil {
		producer.Close()
		return err
	}
	vk, err := valkeyx.Open(ctx, s.valkey)
	if err != nil {
		producer.Close()
		return err
	}
	defer vk.Close()
	// ts-ridecheck joins two topics by partition number (TSD §13.6).
	parts, err := kafkax.PartitionCount(ctx, producer, events.TopicPings)
	if err == nil {
		var n int
		if n, err = kafkax.PartitionCount(ctx, producer, events.TopicRideTrips); err == nil && n != parts {
			err = fmt.Errorf("trust-safety: %s has %d partitions, %s %d; ride check needs them equal",
				events.TopicRideTrips, n, events.TopicPings, parts)
		}
	}
	if err != nil {
		producer.Close()
		return err
	}
	trips := tripclient.New(tripConn)
	svc := &app.Service{Store: store.Store{Pool: pool}, Trips: trips, Routes: trips, Pager: pager.Log{},
		Blocks: blockcache.Cache{VK: vk},
		Sources: evidencesrc.New(evidencesrc.Sources{Trip: tripv1.NewTripServiceClient(tripConn),
			Location: locationv1.NewLocationServiceClient(locationConn)}),
		Objects: objects.Postgres{Pool: pool}, Clock: clock.System{}, ParamSet: paramSet, RuleSet: ruleSet}

	shareConsumer, err := kafkax.NewConsumer(ctx, s.kafka, kafkax.ConsumerOptions{
		Group: "ts-share", Topics: []string{events.TopicTripLifecycle}, Name: service}, events.Share(svc))
	if err != nil {
		producer.Close()
		return err
	}
	importConsumer, err := kafkax.NewConsumer(ctx, s.kafka, kafkax.ConsumerOptions{
		Group: "ts-sos-import", Topics: []string{events.TopicSosFallback}, Name: service}, events.Fallback(svc))
	if err != nil {
		producer.Close()
		return err
	}

	routerConsumer, err := kafkax.NewConsumer(ctx, s.kafka, kafkax.ConsumerOptions{
		Group: "ts-trip-router", Topics: []string{events.TopicTripLifecycle}, Name: service + "-router"}, events.Router(svc))
	if err != nil {
		producer.Close()
		return err
	}
	cells := cellspeed.New(vk)
	rc := &events.RideCheck{Svc: svc, Mon: ridecheck.NewMonitor(), Cells: cells, Partitions: parts, Now: time.Now}
	rideConsumer, err := kafkax.NewConsumer(ctx, s.kafka, kafkax.ConsumerOptions{
		Group: "ts-ridecheck", Topics: []string{events.TopicPings, events.TopicRideTrips}, Name: service + "-ridecheck",
		Quiet: true, CoPartitioned: true, OnAssigned: rc.Assigned}, rc.Handle)
	if err != nil {
		producer.Close()
		return err
	}

	ig := &events.Integrity{Svc: svc, Watch: integrity.New(), Now: time.Now}
	integrityConsumer, err := kafkax.NewConsumer(ctx, s.kafka, kafkax.ConsumerOptions{
		Group: "ts-integrity", Topics: []string{events.TopicPings}, Name: service + "-integrity", Quiet: true,
		OnAssigned: ig.Assigned}, ig.Handle)
	if err != nil {
		producer.Close()
		return err
	}

	identityConsumer, err := kafkax.NewConsumer(ctx, s.kafka, kafkax.ConsumerOptions{
		Group: "ts-identity", Topics: []string{events.TopicAccounts}, Name: service + "-identity"}, events.Identity(svc))
	if err != nil {
		producer.Close()
		return err
	}

	srv := grpcx.NewServer(grpcx.ServerOptions{Service: "trust-safety.rh", Policy: rpcpolicy.For(service),
		Interceptors: authn.ServerInterceptors(config.FromOS(), "TRUST_SAFETY", nil, rpcpolicy.SubjectsFor(service)),
		Reflection:   s.env == "local"})
	safetyv1.RegisterSafetyServiceServer(srv.Server, &grpcapi.Server{App: svc})
	paramsv1.RegisterParamsServiceServer(srv.Server, &params.Server{Store: paramStore})
	srv.Health.SetServingStatus(safetyv1.SafetyService_ServiceDesc.ServiceName, healthpb.HealthCheckResponse_SERVING)
	ln, err := net.Listen("tcp", s.grpcAddr)
	if err != nil {
		producer.Close()
		return err
	}

	lc := run.New(0)
	lc.Go("params", paramStore.Run)
	admin, adminLn, err := lc.AdminServer(s.adminAddr)
	if err != nil {
		producer.Close()
		return err
	}
	lc.ReadyCheck(pool.Ping)
	lc.Go("grpc", func(context.Context) error { return srv.Serve(ln) })
	lc.Go("admin", func(context.Context) error { return admin.Serve(adminLn) })
	lc.Go("share-consumer", shareConsumer.Run)
	lc.Go("sos-import", importConsumer.Run)
	lc.Go("trip-router", routerConsumer.Run)
	lc.Go("ridecheck", rideConsumer.Run)
	lc.Go("integrity", integrityConsumer.Run)
	lc.Go("identity", identityConsumer.Run)
	lc.Go("cell-speeds", func(ctx context.Context) error {
		t := time.NewTicker(10 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-t.C:
				if err := cells.Flush(ctx); err != nil {
					slog.WarnContext(ctx, "cell speeds not written", obs.Err(err))
				}
			}
		}
	})
	lc.Go("ridecheck-sweep", func(ctx context.Context) error {
		return pgdb.Periodic(ctx, pool, "ts-ridecheck-sweep", s.sweepEvery, func(ctx context.Context) error {
			_, err := svc.SweepRideChecks(ctx)
			return err
		})
	})
	relay := &outbox.Relay{Pool: pool, Producer: producer, Source: service}
	lc.Go("outbox-relay", relay.Run)
	lc.Go("sla", func(ctx context.Context) error {
		return pgdb.Periodic(ctx, pool, "ts-sla", s.slaEvery, func(ctx context.Context) error {
			if _, err := svc.EscalateOverdue(ctx); err != nil {
				return err
			}
			return svc.RecordGauges(ctx)
		})
	})
	lc.Go("evidence", func(ctx context.Context) error {
		return pgdb.Periodic(ctx, pool, "ts-evidence", s.evidenceEvery, func(ctx context.Context) error {
			_, err := svc.CaptureDue(ctx)
			return err
		})
	})
	lc.Go("retention", func(ctx context.Context) error {
		return pgdb.Periodic(ctx, pool, "ts-retention", s.retentionEvery, func(ctx context.Context) error {
			if _, err := svc.PurgeDue(ctx); err != nil {
				return err
			}
			_, err := svc.PurgeSignals(ctx)
			return err
		})
	})

	lc.OnStop("stop share consumer", shareConsumer.Stop)
	lc.OnStop("stop sos import", importConsumer.Stop)
	lc.OnStop("stop trip router", routerConsumer.Stop)
	lc.OnStop("stop ride check", rideConsumer.Stop)
	lc.OnStop("stop integrity", integrityConsumer.Stop)
	lc.OnStop("stop identity", identityConsumer.Stop)
	lc.OnStop("drain rpcs", srv.Drain)
	lc.OnStop("publish outbox", relay.Stop)
	lc.OnStop("flush producer", func(ctx context.Context) error { defer producer.Close(); return producer.Flush(ctx) })
	lc.OnStop("admin", admin.Shutdown)
	lc.OnStop("flush telemetry", tel.Shutdown)

	slog.InfoContext(ctx, "trust-safety serving", "grpc", s.grpcAddr, "admin", s.adminAddr)
	return lc.Run(ctx)
}
