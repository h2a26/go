// Command ledger runs the ledger service (payments-ledger TSD).
//
//	ledger serve     gRPC API, posting consumers and outbox relay
//	ledger migrate   apply the embedded schema migrations and exit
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

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	ledgerv1 "github.com/h2a26/go/gen/rh/ledger/v1"
	paramsv1 "github.com/h2a26/go/gen/rh/params/v1"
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
	"github.com/h2a26/go/services/ledger/internal/chart"
	"github.com/h2a26/go/services/ledger/internal/events"
	"github.com/h2a26/go/services/ledger/internal/grpcapi"
	"github.com/h2a26/go/services/ledger/internal/postings"
	"github.com/h2a26/go/services/ledger/internal/store"
	"github.com/h2a26/go/services/ledger/migrations"
)

const service = "ledger"

// version is set at build time: -ldflags "-X main.version=$(git describe)".
var version = "dev"

func main() {
	if len(os.Args) != 2 || (os.Args[1] != "serve" && os.Args[1] != "migrate") {
		fmt.Fprintln(os.Stderr, "usage: ledger serve|migrate")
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
		slog.ErrorContext(ctx, "ledger exited", obs.Err(err))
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
	invariantEvery time.Duration
}

func load() (settings, error) {
	e := config.FromOS()
	s := settings{
		env:         e.String("ENV", "local"),
		databaseURL: e.Required("LEDGER_DATABASE_URL"),
		grpcAddr:    e.String("LEDGER_GRPC_ADDR", ":9900"),
		adminAddr:   e.String("LEDGER_ADMIN_ADDR", ":9901"),
		// Nightly invariant checks (payments-ledger TSD §5.8).
		invariantEvery: e.Duration("LEDGER_INVARIANTS_EVERY", 24*time.Hour),
		kafka:          kafkax.ConfigFromEnv(e, service),
	}
	s.migrateOnStart = e.Bool("LEDGER_MIGRATE_ON_START", s.env == "local")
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
		// Partitioning, the watermark and finance-reviewed templates for payouts are not
		// built yet.
		return errors.New("ledger: only ENV=local is supported")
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
	producer, err := kafkax.NewProducer(ctx, s.kafka)
	if err != nil {
		pool.Close()
		return err
	}
	// Parameter sets (ADR-0018): the close margin (PAY-P-16) and the chart of accounts
	// (PAY-P-17, four-eyes, Finance's; TSD §5.12).
	paramStore := &params.Store{Pool: pool, Service: service, Clock: clock.System{}, Emit: params.Outbox(service)}
	settings := params.Register(paramStore, params.Def[chart.Settings]{Name: service, Default: chart.DefaultSettings,
		Validate: params.Validator(chart.Settings.Validate), Stamp: func(c *chart.Settings, v params.Version) { c.Ref = v.Ref }})
	chartSet := params.Register(paramStore, params.Def[chart.Chart]{Name: service + ".chart", FourEyes: true,
		Default: chart.Default, Validate: params.Validator(chart.Chart.Validate),
		Stamp: func(c *chart.Chart, v params.Version) { c.Ref = v.Ref }})
	if err := paramStore.Start(ctx); err != nil {
		producer.Close()
		pool.Close()
		return err
	}
	st := store.Store{Pool: pool, Chart: func() chart.Chart { c, _ := chartSet.Get(); return c },
		Settings: func() chart.Settings { c, _ := settings.Get(); return c }}
	tripConsumer, err := kafkax.NewConsumer(ctx, s.kafka, kafkax.ConsumerOptions{
		Group: "led-trip", Topics: []string{events.TopicTripLifecycle}, Name: service,
	}, events.Trip(st))
	if err != nil {
		producer.Close()
		pool.Close()
		return err
	}
	payConsumer, err := kafkax.NewConsumer(ctx, s.kafka, kafkax.ConsumerOptions{
		Group: "led-pay", Topics: []string{events.TopicChargeLifecycle}, Name: service,
	}, events.Payments(st))
	if err != nil {
		producer.Close()
		pool.Close()
		return err
	}
	voucherConsumer, err := kafkax.NewConsumer(ctx, s.kafka, kafkax.ConsumerOptions{
		Group: "led-voucher", Topics: []string{events.TopicPromoLifecycle}, Name: service,
	}, events.Vouchers(st))
	if err != nil {
		producer.Close()
		pool.Close()
		return err
	}
	settleConsumer, err := kafkax.NewConsumer(ctx, s.kafka, kafkax.ConsumerOptions{
		Group: "led-settle", Topics: []string{events.TopicSettlement}, Name: service,
	}, events.Settlement(st))
	if err != nil {
		producer.Close()
		pool.Close()
		return err
	}
	payoutConsumer, err := kafkax.NewConsumer(ctx, s.kafka, kafkax.ConsumerOptions{
		Group: "led-payout", Topics: []string{events.TopicPayout}, Name: service,
	}, events.Payouts(st))
	if err != nil {
		producer.Close()
		pool.Close()
		return err
	}

	srv := grpcx.NewServer(grpcx.ServerOptions{Service: "ledger.rh", Policy: rpcpolicy.For(service),
		Interceptors: authn.ServerInterceptors(config.FromOS(), "LEDGER", nil, rpcpolicy.SubjectsFor(service)), Reflection: s.env == "local"})
	ledgerv1.RegisterLedgerServiceServer(srv.Server, &grpcapi.Server{Store: st})
	paramsv1.RegisterParamsServiceServer(srv.Server, &params.Server{Store: paramStore})
	srv.Health.SetServingStatus(ledgerv1.LedgerService_ServiceDesc.ServiceName, healthpb.HealthCheckResponse_SERVING)
	ln, err := net.Listen("tcp", s.grpcAddr)
	if err != nil {
		return err
	}

	lc := run.New(0)
	admin, adminLn, err := lc.AdminServer(s.adminAddr)
	if err != nil {
		return err
	}
	lc.ReadyCheck(pool.Ping)
	lc.Go("grpc", func(context.Context) error { return srv.Serve(ln) })
	lc.Go("admin", func(context.Context) error { return admin.Serve(adminLn) })
	lc.Go("trip-consumer", tripConsumer.Run)
	lc.Go("pay-consumer", payConsumer.Run)
	lc.Go("voucher-consumer", voucherConsumer.Run)
	lc.Go("settle-consumer", settleConsumer.Run)
	lc.Go("payout-consumer", payoutConsumer.Run)
	relay := &outbox.Relay{Pool: pool, Producer: producer, Source: service}
	lc.Go("outbox-relay", relay.Run)
	lc.Go("params", paramStore.Run)

	// Daily close (PAY-BR-22, TSD §5.12): one pod closes each due day, oldest first.
	meter := otel.Meter("github.com/h2a26/go/services/ledger")
	closeFailures, _ := meter.Int64Counter("rh_ledger_close_failures_total",
		metric.WithDescription("Day closes refused or failed; the day stays open"))
	behind, _ := meter.Int64Gauge("rh_ledger_closed_through_days",
		metric.WithDescription("Days between the last closed business day and yesterday (MYT); above 1 alerts"))
	lc.Go("day-close", func(ctx context.Context) error {
		return pgdb.Periodic(ctx, pool, "ledger:day-close", time.Minute, func(ctx context.Context) error {
			cfg, _ := settings.Get()
			now := time.Now()
			days, err := st.CloseDue(ctx, now, time.Duration(cfg.CloseMarginMinutes)*time.Minute)
			for _, d := range days {
				slog.InfoContext(ctx, "ledger day closed", "business_date", d, "params", cfg.Ref)
			}
			if err != nil {
				closeFailures.Add(ctx, 1)
				slog.ErrorContext(ctx, "ledger day close failed", obs.Err(err))
			}
			through, terr := st.ClosedThrough(ctx)
			if terr == nil && through != "" {
				last, _ := time.Parse(time.DateOnly, through)
				yesterday, _ := time.Parse(time.DateOnly, postings.BusinessDate(now.AddDate(0, 0, -1)))
				behind.Record(ctx, int64(yesterday.Sub(last).Hours()/24))
			}
			return nil
		})
	})
	trial, _ := otel.Meter("github.com/h2a26/go/services/ledger").Int64Gauge("rh_ledger_trial_balance_minor",
		metric.WithDescription("Sum of debits minus credits over every entry; must be 0"))
	lc.Go("trial-balance", func(ctx context.Context) error {
		return pgdb.Periodic(ctx, pool, "trial-balance", 5*time.Minute, func(ctx context.Context) error {
			tb, err := st.NetOfAllEntries(ctx)
			if err != nil {
				return err
			}
			trial.Record(ctx, tb)
			if tb != 0 {
				slog.ErrorContext(ctx, "trial balance is not zero", "trial_balance_minor", tb)
			}
			return nil
		})
	})

	violations, _ := otel.Meter("github.com/h2a26/go/services/ledger").Int64Gauge("rh_ledger_invariant_violations",
		metric.WithDescription("Broken ledger invariants found by the last nightly check, by check; must be 0"))
	stale, _ := otel.Meter("github.com/h2a26/go/services/ledger").Int64Gauge("rh_ledger_stale_receivables",
		metric.WithDescription("Rider receivables open for more than 7 days"))
	lc.Go("invariants", func(ctx context.Context) error {
		return pgdb.Periodic(ctx, pool, "ledger:invariants", s.invariantEvery, func(ctx context.Context) error {
			vs, n, err := st.Invariants(ctx, time.Now())
			if err != nil {
				return err
			}
			counts := map[string]int64{store.CheckDayBalance: 0, store.CheckAccountBalance: 0, store.CheckNegativeAccount: 0,
				store.CheckOverpaid: 0}
			for _, v := range vs {
				counts[v.Check]++
				slog.ErrorContext(ctx, "ledger invariant broken", "check", v.Check, "subject", v.Subject, "amount_minor", v.Amount)
			}
			for check, c := range counts {
				violations.Record(ctx, c, metric.WithAttributes(attribute.String("check", check)))
			}
			stale.Record(ctx, int64(n))
			slog.InfoContext(ctx, "ledger invariants checked", "violations", len(vs), "stale_receivables", n)
			return nil
		})
	})

	lc.OnStop("stop trip consumer", tripConsumer.Stop)
	lc.OnStop("stop pay consumer", payConsumer.Stop)
	lc.OnStop("stop voucher consumer", voucherConsumer.Stop)
	lc.OnStop("stop settle consumer", settleConsumer.Stop)
	lc.OnStop("stop payout consumer", payoutConsumer.Stop)
	lc.OnStop("drain rpcs", srv.Drain)
	lc.OnStop("publish outbox", relay.Stop)
	lc.OnStop("flush producer", func(ctx context.Context) error { defer producer.Close(); return producer.Flush(ctx) })
	lc.OnStop("close pool", func(context.Context) error { pool.Close(); return nil })
	lc.OnStop("admin", admin.Shutdown)
	lc.OnStop("flush telemetry", tel.Shutdown)

	slog.InfoContext(ctx, "ledger serving", "grpc", s.grpcAddr, "admin", s.adminAddr)
	return lc.Run(ctx)
}
