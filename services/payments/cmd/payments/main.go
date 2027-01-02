// Command payments runs the payments service (payments-ledger TSD).
//
//	payments serve     gRPC API, Temporal worker, consumers, outbox relay and, locally,
//	                   the stand-in PSP's card page
//	payments migrate   apply the embedded schema migrations and exit
//
// Configuration is environment variables (deploy/local/.env.example lists them).
package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"time"

	"go.temporal.io/sdk/client"
	tlog "go.temporal.io/sdk/log"
	"go.temporal.io/sdk/worker"
	"google.golang.org/grpc"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	paramsv1 "github.com/h2a26/go/gen/rh/params/v1"
	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	"github.com/h2a26/go/internal/authn"
	"github.com/h2a26/go/internal/clock"
	"github.com/h2a26/go/internal/config"
	"github.com/h2a26/go/internal/fieldcrypt"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/internal/kafkax"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/internal/outbox"
	"github.com/h2a26/go/internal/params"
	"github.com/h2a26/go/internal/pgdb"
	"github.com/h2a26/go/internal/rpcpolicy"
	"github.com/h2a26/go/internal/run"
	"github.com/h2a26/go/services/payments/internal/app"
	"github.com/h2a26/go/services/payments/internal/domain"
	"github.com/h2a26/go/services/payments/internal/events"
	"github.com/h2a26/go/services/payments/internal/grpcapi"
	"github.com/h2a26/go/services/payments/internal/ledgerclient"
	"github.com/h2a26/go/services/payments/internal/payouts"
	"github.com/h2a26/go/services/payments/internal/pricingclient"
	pspport "github.com/h2a26/go/services/payments/internal/psp"
	"github.com/h2a26/go/services/payments/internal/psp/devpsp"
	railsport "github.com/h2a26/go/services/payments/internal/rails"
	"github.com/h2a26/go/services/payments/internal/rails/sim"
	"github.com/h2a26/go/services/payments/internal/recon"
	"github.com/h2a26/go/services/payments/internal/riskclient"
	"github.com/h2a26/go/services/payments/internal/store"
	"github.com/h2a26/go/services/payments/internal/supplyclient"
	"github.com/h2a26/go/services/payments/internal/tripclient"
	"github.com/h2a26/go/services/payments/internal/workflows"
	"github.com/h2a26/go/services/payments/migrations"
)

const service = "payments"

// version is set at build time: -ldflags "-X main.version=$(git describe)".
var version = "dev"

func main() {
	if len(os.Args) != 2 || (os.Args[1] != "serve" && os.Args[1] != "migrate") {
		fmt.Fprintln(os.Stderr, "usage: payments serve|migrate")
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
		slog.ErrorContext(ctx, "payments exited", obs.Err(err))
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
	temporalHost   string
	temporalNS     string
	ledgerAddr     string
	tripAddr       string
	pricingAddr    string
	safetyAddr     string
	devPSPAddr     string
	devPSPURL      string
	params         domain.Params
	debtSweep      time.Duration
	writeOffEvery  time.Duration
	reconEvery     time.Duration
	disputeEvery   time.Duration
	devPSPFeeBps   int
	devRailFee     int
	supplyAddr     string
	localSecret    string
}

func load() (settings, error) {
	e := config.FromOS()
	p := domain.DefaultParams()
	s := settings{
		env:          e.String("ENV", "local"),
		databaseURL:  e.Required("PAYMENTS_DATABASE_URL"),
		grpcAddr:     e.String("PAYMENTS_GRPC_ADDR", ":9910"),
		adminAddr:    e.String("PAYMENTS_ADMIN_ADDR", ":9911"),
		kafka:        kafkax.ConfigFromEnv(e, service),
		temporalHost: e.String("TEMPORAL_HOSTPORT", "localhost:7233"),
		temporalNS:   e.String("TEMPORAL_NAMESPACE", "rh"),
		ledgerAddr:   e.Required("PAYMENTS_LEDGER_ADDR"),
		tripAddr:     e.String("PAYMENTS_TRIP_ADDR", "localhost:9100"),
		pricingAddr:  e.String("PAYMENTS_PRICING_ADDR", "localhost:9500"),
		safetyAddr:   e.String("PAYMENTS_SAFETY_ADDR", "localhost:9930"),
		devPSPAddr:   e.String("PAYMENTS_DEVPSP_ADDR", "localhost:9912"),
		devPSPURL:    e.String("PAYMENTS_DEVPSP_URL", "http://localhost:9912"),
		debtSweep:    e.Duration("PAYMENTS_DEBT_SWEEP", 15*time.Minute),
		// PAY-BR-17: nightly; the job takes whatever is due, so a missed run catches up.
		writeOffEvery: e.Duration("PAYMENTS_WRITEOFF_EVERY", 24*time.Hour),
		// TSD §5.13: each run takes whatever is new; Finance can also run it at once.
		reconEvery:   e.Duration("PAYMENTS_RECON_EVERY", 15*time.Minute),
		disputeEvery: e.Duration("PAYMENTS_DISPUTE_EVERY", time.Minute),
		devPSPFeeBps: e.Int("DEVPSP_FEE_BPS", sim.DefaultFeeBps),
		devRailFee:   e.Int("DEVRAIL_FEE_MINOR", sim.DefaultPayoutFee),
		supplyAddr:   e.String("PAYMENTS_SUPPLY_ADDR", "localhost:9300"),
		localSecret:  e.String("PAYMENTS_LOCAL_SECRET", ""),
	}
	var schedule []time.Duration
	for _, v := range e.List("PAYMENTS_CAPTURE_SCHEDULE", []string{"0s", "1h", "24h", "72h"}) {
		d, err := time.ParseDuration(v)
		if err != nil || d < 0 {
			return s, fmt.Errorf("PAYMENTS_CAPTURE_SCHEDULE: %q is not a duration", v)
		}
		schedule = append(schedule, d)
	}
	p.Schedule = schedule
	p.DebtLimit = int64(e.Int("PAYMENTS_DEBT_LIMIT_MINOR", int(p.DebtLimit)))
	p.DebtBlock = e.Duration("PAYMENTS_DEBT_BLOCK_AFTER", p.DebtBlock)
	p.CarriedLimit = int64(e.Int("PAYMENTS_CARRIED_LIMIT_MINOR", int(p.CarriedLimit)))
	s.params = p
	s.migrateOnStart = e.Bool("PAYMENTS_MIGRATE_ON_START", s.env == "local")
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
		// Only the stand-in PSP, rails and bank exist, and card tokens are not
		// KMS-encrypted yet (ADR-0021).
		return errors.New("payments: only ENV=local is supported")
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
	// No DNS service config: grpc-go would first look up a _grpc_config TXT record, and a
	// slow resolver then spends the SDK's whole connect timeout.
	tc, err := client.Dial(client.Options{HostPort: s.temporalHost, Namespace: s.temporalNS,
		Logger:            tlog.NewStructuredLogger(workflows.QuietLogger()),
		ConnectionOptions: client.ConnectionOptions{DialOptions: []grpc.DialOption{grpc.WithDisableServiceConfig()}}})
	if err != nil {
		return fmt.Errorf("temporal: %w", err)
	}
	defer tc.Close()
	ledgerConn, err := grpcx.Dial(s.ledgerAddr, grpcx.ClientOptions{})
	if err != nil {
		return err
	}
	defer ledgerConn.Close()
	tripConn, err := grpcx.Dial(s.tripAddr, grpcx.ClientOptions{})
	if err != nil {
		return err
	}
	defer tripConn.Close()
	pricingConn, err := grpcx.Dial(s.pricingAddr, grpcx.ClientOptions{})
	if err != nil {
		return err
	}
	defer pricingConn.Close()
	safetyConn, err := grpcx.Dial(s.safetyAddr, grpcx.ClientOptions{})
	if err != nil {
		return err
	}
	defer safetyConn.Close()
	producer, err := kafkax.NewProducer(ctx, s.kafka)
	if err != nil {
		return err
	}

	// PSP adapters by name (PAY-P-15). Locally only the stand-in exists, with the simulated
	// rails behind it (ADR-0021 D3): it records what it moves, settles it in batches and
	// pays the batches into the stand-in bank.
	if err := sim.Migrate(ctx, pool); err != nil {
		return err
	}
	rails := &sim.Store{Pool: pool, FeeBps: int64(s.devPSPFeeBps), PayoutFee: int64(s.devRailFee)}
	psp := devpsp.New(s.devPSPURL)
	psp.Book = rails
	adapters := pspport.Registry{psp.Name(): psp}

	// Parameter sets (ADR-0018): seeded from the code defaults, then changed only through
	// ops-bff with four-eyes approval.
	paramStore := &params.Store{Pool: pool, Service: service, Clock: clock.System{}, Emit: params.Outbox(service)}
	paramSet := params.Register(paramStore, params.Def[domain.Params]{Name: service, FourEyes: true,
		Default: domain.DefaultParams, Validate: params.Validator(domain.Params.Validate),
		Override: s.override,
		Stamp:    func(p *domain.Params, v params.Version) { p.Ref = v.Ref },
		// Checks against the active version and the running service, on proposals only
		// (conventions §7): reason codes are never removed, routes name registered adapters.
		Change: func(active, next domain.Params) error {
			if err := next.Refunds.CheckChange(active.Refunds); err != nil {
				return err
			}
			return next.Refunds.CheckRoutes(func(name string) bool { _, ok := adapters.Get(name); return ok })
		},
	})
	if err := paramStore.Start(ctx); err != nil {
		producer.Close()
		return err
	}
	starter := workflows.Starter{C: tc}
	svc := &app.Service{Store: store.Store{Pool: pool}, PSP: psp, PSPs: adapters, Workflows: starter, RefundRuns: starter,
		Trips: tripclient.New(tripConn), Fares: pricingclient.New(pricingConn), Ledger: ledgerclient.New(ledgerConn), Clock: clock.System{}, ParamSet: paramSet,
		Risk: riskclient.New(safetyConn)}

	w := worker.New(tc, workflows.TaskQueue, worker.Options{})
	workflows.Register(w, &workflows.Activities{App: svc})

	tripConsumer, err := kafkax.NewConsumer(ctx, s.kafka, kafkax.ConsumerOptions{
		Group: "pay-trip", Topics: []string{events.TopicTripLifecycle}, Name: service,
	}, events.Trips(svc))
	if err != nil {
		producer.Close()
		return err
	}
	debtConsumer, err := kafkax.NewConsumer(ctx, s.kafka, kafkax.ConsumerOptions{
		Group: "pay-debt", Topics: []string{events.TopicJournals}, Name: service,
	}, events.Journals(svc))
	if err != nil {
		producer.Close()
		return err
	}

	srv := grpcx.NewServer(grpcx.ServerOptions{Service: "payments.rh", Policy: rpcpolicy.For(service),
		Interceptors: authn.ServerInterceptors(config.FromOS(), "PAYMENTS", nil, rpcpolicy.SubjectsFor(service)), Reflection: s.env == "local"})
	reconciler := &recon.Engine{Pool: pool, Ledger: ledgerclient.New(ledgerConn),
		Settlements: []railsport.Settlements{sim.Settlements{Store: rails, Name: psp.Name()}},
		Banks:       []railsport.BankStatements{sim.Bank{Store: rails}},
		Params:      func() domain.ReconParams { p, _ := paramSet.Get(); return p.Recon }}
	secret, err := base64.StdEncoding.DecodeString(s.localSecret)
	if err != nil || len(secret) == 0 {
		producer.Close()
		return errors.New("payments: PAYMENTS_LOCAL_SECRET must be a base64 key")
	}
	crypto, err := fieldcrypt.NewLocal(service, secret)
	if err != nil {
		producer.Close()
		return err
	}
	supplyConn, err := grpcx.Dial(s.supplyAddr, grpcx.ClientOptions{})
	if err != nil {
		producer.Close()
		return err
	}
	defer supplyConn.Close()
	payoutRail := sim.PayoutRail{Store: rails, Name: "simrail"}
	payoutSvc := &payouts.Service{Pool: pool, Crypto: crypto, Rail: payoutRail, Names: supplyclient.New(supplyConn),
		Params: func() domain.Params { p, _ := paramSet.Get(); return p }, Ledger: ledgerclient.New(ledgerConn)}
	svc.Transfers, svc.Vouchers = payoutSvc, pricingclient.Vouchers{C: pricingv1.NewPricingServiceClient(pricingConn)}
	svc.Disputes = sim.Disputes{Store: rails, Name: psp.Name()}
	riskConsumer, err := kafkax.NewConsumer(ctx, s.kafka, kafkax.ConsumerOptions{
		Group: "pay-risk", Topics: []string{events.TopicSafety}, Name: service,
	}, events.Risk(payoutSvc))
	if err != nil {
		producer.Close()
		return err
	}
	paymentsv1.RegisterPaymentsServiceServer(srv.Server, &grpcapi.Server{App: svc, Recon: reconciler, Payouts: payoutSvc})
	paramsv1.RegisterParamsServiceServer(srv.Server, &params.Server{Store: paramStore})
	srv.Health.SetServingStatus(paymentsv1.PaymentsService_ServiceDesc.ServiceName, healthpb.HealthCheckResponse_SERVING)
	ln, err := net.Listen("tcp", s.grpcAddr)
	if err != nil {
		producer.Close()
		return err
	}
	pspLn, err := net.Listen("tcp", s.devPSPAddr)
	if err != nil {
		producer.Close()
		return err
	}
	pspMux := http.NewServeMux()
	pspMux.Handle("/", psp.Handler())
	pspMux.Handle("/sandbox/", rails.Sandbox(psp.Name()))
	pspSrv := &http.Server{Handler: pspMux, ReadHeaderTimeout: 5 * time.Second}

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
	lc.Go("devpsp", func(context.Context) error {
		if err := pspSrv.Serve(pspLn); !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	})
	lc.Go("temporal-worker", func(ctx context.Context) error {
		if err := w.Start(); err != nil {
			return err
		}
		<-ctx.Done()
		return nil
	})
	lc.Go("trip-consumer", tripConsumer.Run)
	lc.Go("debt-consumer", debtConsumer.Run)
	lc.Go("risk-consumer", riskConsumer.Run)
	relay := &outbox.Relay{Pool: pool, Producer: producer, Source: service}
	lc.Go("outbox-relay", relay.Run)
	lc.Go("debt-sweeper", func(ctx context.Context) error {
		return pgdb.Periodic(ctx, pool, "debt-sweeper", s.debtSweep, func(ctx context.Context) error {
			_, err := svc.SweepDebt(ctx)
			return err
		})
	})
	lc.Go("devpsp-settlement", func(ctx context.Context) error {
		// The stand-in PSP's nightly settlement: a missed night catches up.
		return pgdb.Periodic(ctx, pool, "devpsp:settlement", time.Minute, func(ctx context.Context) error {
			_, err := rails.CutDaily(ctx, psp.Name())
			return err
		})
	})
	lc.Go("devrail-process", func(ctx context.Context) error {
		// The stand-in payout rail pays, fails and returns transfers (TSD §5.14).
		return pgdb.Periodic(ctx, pool, "devrail:process", time.Minute, rails.ProcessPayouts)
	})
	lc.Go("payout-batch", func(ctx context.Context) error {
		// The daily payout batch, once the ledger has closed the day (PAY-BR-28).
		return pgdb.Periodic(ctx, pool, "payments:payout-batch", time.Minute, func(ctx context.Context) error {
			_, err := payoutSvc.Batch(ctx)
			return err
		})
	})
	lc.Go("payout-submit", func(ctx context.Context) error {
		return pgdb.Periodic(ctx, pool, "payments:payout-submit", time.Minute, func(ctx context.Context) error {
			_, err := payoutSvc.Send(ctx)
			return err
		})
	})
	lc.Go("payout-events", func(ctx context.Context) error {
		return pgdb.Periodic(ctx, pool, "payments:payout-events", time.Minute, func(ctx context.Context) error {
			_, err := payoutSvc.Outcomes(ctx)
			return err
		})
	})
	lc.Go("checkout-sweep", func(ctx context.Context) error {
		return pgdb.Periodic(ctx, pool, "payments:checkout-sweep", time.Minute, func(ctx context.Context) error {
			_, err := svc.SweepCheckouts(ctx)
			return err
		})
	})
	lc.Go("settlement-sweep", func(ctx context.Context) error {
		// Balance payments whose PSP answer was never recorded (PAY-BR-05).
		return pgdb.Periodic(ctx, pool, "payments:settlement-sweep", time.Minute, func(ctx context.Context) error {
			_, err := svc.SweepSettlements(ctx)
			return err
		})
	})
	lc.Go("refund-sweep", func(ctx context.Context) error {
		// Approved card refunds whose payment never started (PAY-BR-18).
		return pgdb.Periodic(ctx, pool, "payments:refund-sweep", time.Minute, func(ctx context.Context) error {
			_, err := svc.SweepRefunds(ctx)
			return err
		})
	})
	lc.Go("dispute-events", func(ctx context.Context) error {
		// The stand-in's scheme decides due disputes; then their outcomes are applied (E4b).
		return pgdb.Periodic(ctx, pool, "payments:dispute-events", s.disputeEvery, func(ctx context.Context) error {
			if err := rails.DecideDisputes(ctx); err != nil {
				return err
			}
			_, err := svc.ApplyDisputes(ctx)
			return err
		})
	})
	lc.Go("dispute-submit", func(ctx context.Context) error {
		// Evidence goes PAY-P-24 before a case's deadline unless Finance answered (PAY-BR-34).
		return pgdb.Periodic(ctx, pool, "payments:dispute-submit", s.disputeEvery, func(ctx context.Context) error {
			_, err := svc.SubmitDueEvidence(ctx)
			return err
		})
	})
	lc.Go("recon", func(ctx context.Context) error {
		return pgdb.Periodic(ctx, pool, "payments:recon", s.reconEvery, func(ctx context.Context) error {
			_, err := reconciler.Run(ctx)
			return err
		})
	})
	lc.Go("write-off", func(ctx context.Context) error {
		return pgdb.Periodic(ctx, pool, "payments:write-off", s.writeOffEvery, func(ctx context.Context) error {
			_, err := svc.WriteOff(ctx)
			return err
		})
	})

	lc.OnStop("stop trip consumer", tripConsumer.Stop)
	lc.OnStop("stop debt consumer", debtConsumer.Stop)
	lc.OnStop("stop risk consumer", riskConsumer.Stop)
	lc.OnStop("stop temporal worker", func(context.Context) error { w.Stop(); return nil })
	lc.OnStop("drain rpcs", srv.Drain)
	lc.OnStop("devpsp", pspSrv.Shutdown)
	lc.OnStop("publish outbox", relay.Stop)
	lc.OnStop("flush producer", func(ctx context.Context) error { defer producer.Close(); return producer.Flush(ctx) })
	lc.OnStop("admin", admin.Shutdown)
	lc.OnStop("flush telemetry", tel.Shutdown)

	slog.InfoContext(ctx, "payments serving", "grpc", s.grpcAddr, "admin", s.adminAddr, "devpsp", s.devPSPURL,
		"capture_schedule", fmt.Sprint(s.params.Schedule))
	return lc.Run(ctx)
}

// override applies the local knobs that are set in the environment over every loaded
// parameter version (params.Def.Override); payments serves ENV=local only.
func (s settings) override(p *domain.Params) {
	if _, ok := os.LookupEnv("PAYMENTS_CAPTURE_SCHEDULE"); ok {
		p.Schedule = s.params.Schedule
	}
	if _, ok := os.LookupEnv("PAYMENTS_DEBT_LIMIT_MINOR"); ok {
		p.DebtLimit = s.params.DebtLimit
	}
	if _, ok := os.LookupEnv("PAYMENTS_DEBT_BLOCK_AFTER"); ok {
		p.DebtBlock = s.params.DebtBlock
	}
	if _, ok := os.LookupEnv("PAYMENTS_CARRIED_LIMIT_MINOR"); ok {
		p.CarriedLimit = s.params.CarriedLimit
	}
}
