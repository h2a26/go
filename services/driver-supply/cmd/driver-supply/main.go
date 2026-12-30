// Command driver-supply runs the driver-supply service (driver-supply TSD).
//
//	driver-supply serve     gRPC API, consumers, outbox relay, sweeper and expiry jobs
//	driver-supply migrate   apply the embedded schema migrations and exit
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
	"sync"
	"time"

	"google.golang.org/grpc"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	supplyv1 "github.com/h2a26/go/gen/rh/driversupply/v1"
	paramsv1 "github.com/h2a26/go/gen/rh/params/v1"
	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	"github.com/h2a26/go/internal/authn"
	"github.com/h2a26/go/internal/clock"
	"github.com/h2a26/go/internal/config"
	"github.com/h2a26/go/internal/driverstate"
	"github.com/h2a26/go/internal/fieldcrypt"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/internal/kafkax"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/internal/outbox"
	"github.com/h2a26/go/internal/params"
	"github.com/h2a26/go/internal/pgdb"
	"github.com/h2a26/go/internal/rpcpolicy"
	"github.com/h2a26/go/internal/run"
	"github.com/h2a26/go/internal/svctypes"
	"github.com/h2a26/go/internal/valkeyx"
	"github.com/h2a26/go/services/driver-supply/internal/adapters/devstore"
	"github.com/h2a26/go/services/driver-supply/internal/adapters/devvendor"
	"github.com/h2a26/go/services/driver-supply/internal/adapters/events"
	"github.com/h2a26/go/services/driver-supply/internal/adapters/grpcapi"
	"github.com/h2a26/go/services/driver-supply/internal/adapters/identityclient"
	"github.com/h2a26/go/services/driver-supply/internal/adapters/postgres"
	"github.com/h2a26/go/services/driver-supply/internal/adapters/riskclient"
	"github.com/h2a26/go/services/driver-supply/internal/app"
	"github.com/h2a26/go/services/driver-supply/internal/domain"
	"github.com/h2a26/go/services/driver-supply/migrations"
)

const service = "driver-supply"

// version is set at build time: -ldflags "-X main.version=$(git describe)".
var version = "dev"

func main() {
	if len(os.Args) != 2 || (os.Args[1] != "serve" && os.Args[1] != "migrate") {
		fmt.Fprintln(os.Stderr, "usage: driver-supply serve|migrate")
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
		slog.ErrorContext(ctx, "driver-supply exited", obs.Err(err))
		_ = tel.Shutdown(context.WithoutCancel(ctx))
		os.Exit(1)
	}
}

type settings struct {
	env            string
	databaseURL    string
	grpcAddr       string
	adminAddr      string
	identityAddr   string
	safetyAddr     string
	pricingAddr    string
	tokenIssuer    string
	jwksURL        string
	localSecret    string
	devLiveness    string
	devstoreAddr   string
	devstoreURL    string
	devstoreDir    string
	migrateOnStart bool
	sweepEvery     time.Duration
	expiryEvery    time.Duration
	kafka          kafkax.Config
	valkey         valkeyx.Config
}

func load() (settings, error) {
	e := config.FromOS()
	s := settings{
		env:          e.String("ENV", "local"),
		databaseURL:  e.Required("SUPPLY_DATABASE_URL"),
		grpcAddr:     e.String("SUPPLY_GRPC_ADDR", ":9300"),
		adminAddr:    e.String("SUPPLY_ADMIN_ADDR", ":9301"),
		identityAddr: e.String("SUPPLY_IDENTITY_ADDR", "localhost:9200"),
		// trust-safety's CheckRisk (GO_ONLINE); unreachable means the local flags decide (TSD §6).
		safetyAddr:  e.String("SUPPLY_TRUST_SAFETY_ADDR", "localhost:9930"),
		pricingAddr: e.String("SUPPLY_PRICING_ADDR", "localhost:9500"),
		tokenIssuer: e.String("SUPPLY_TOKEN_ISSUER", "http://localhost:9202"),
		localSecret: e.String("SUPPLY_LOCAL_SECRET", ""),
		devLiveness: e.String("SUPPLY_DEV_LIVENESS", devvendor.Pass),
		// The local stand-in for the photo bucket (TSD §5.8): where it listens, the address
		// phones and browsers reach it at, and its folder.
		devstoreAddr: e.String("SUPPLY_DEVSTORE_ADDR", ":9302"),
		devstoreURL:  e.String("SUPPLY_DEVSTORE_URL", "http://localhost:9302"),
		devstoreDir:  e.String("SUPPLY_DEVSTORE_DIR", "data/driver-documents"),
		sweepEvery:   e.Duration("SUPPLY_SWEEP_EVERY", time.Minute),
		expiryEvery:  e.Duration("SUPPLY_EXPIRY_EVERY", 5*time.Minute),
		kafka:        kafkax.ConfigFromEnv(e, service),
		valkey:       valkeyx.ConfigFromEnv(e),
	}
	s.jwksURL = e.String("SUPPLY_JWKS_URL", s.tokenIssuer+"/.well-known/jwks.json")
	s.migrateOnStart = e.Bool("SUPPLY_MIGRATE_ON_START", s.env == "local")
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
		// The liveness vendor, CheckRisk, KMS and S3 adapters are not built yet; the
		// stand-ins must never decide for real drivers.
		return errors.New("driver-supply: only ENV=local is supported until the vendor adapters exist")
	}
	secret, err := base64.StdEncoding.DecodeString(s.localSecret)
	if err != nil {
		return fmt.Errorf("driver-supply: SUPPLY_LOCAL_SECRET must be base64: %w", err)
	}
	crypto, err := fieldcrypt.NewLocal(service, secret)
	if err != nil {
		return err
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
	vk, err := valkeyx.Open(ctx, s.valkey)
	if err != nil {
		pool.Close()
		return err
	}
	identityConn, err := grpcx.Dial(s.identityAddr, grpcx.ClientOptions{})
	if err != nil {
		return err
	}
	pricingConn, err := grpcx.Dial(s.pricingAddr, grpcx.ClientOptions{})
	if err != nil {
		return err
	}
	safetyConn, err := grpcx.Dial(s.safetyAddr, grpcx.ClientOptions{})
	if err != nil {
		return err
	}
	producer, err := kafkax.NewProducer(ctx, s.kafka)
	if err != nil {
		return err
	}

	// Parameter sets (ADR-0018): seeded from the code defaults, then changed only through
	// ops-bff with four-eyes approval.
	paramStore := &params.Store{Pool: pool, Service: service, Clock: clock.System{}, Emit: params.Outbox(service)}
	paramSet := params.Register(paramStore, params.Def[domain.Params]{Name: service, FourEyes: true,
		Default: domain.DefaultParams, Validate: params.Validator(app.ValidateParams),
		Stamp: func(p *domain.Params, v params.Version) { p.Ref = v.Ref },
	})
	// The service type registry is pricing's (ADR-0020 r2): read at start and polled; the
	// launch registry stands in while pricing cannot be reached.
	types := svctypes.NewReader(svctypes.FromPricing(pricingv1.NewPricingServiceClient(pricingConn)))
	rctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	if err := types.Refresh(rctx); err != nil {
		slog.WarnContext(ctx, "service type registry not read; starting from the launch registry", obs.Err(err))
	}
	cancel()
	ruleSet := params.Register(paramStore, params.Def[domain.ServiceRules]{Name: service + ".service_rules", FourEyes: true,
		Default: domain.DefaultServiceRules, Validate: params.Validator(domain.ServiceRules.Validate),
		Change: func(_, next domain.ServiceRules) error { return next.CheckTypes(types.Get()) },
		Stamp:  func(p *domain.ServiceRules, v params.Version) { p.Ref = v.Ref },
	})
	if err := paramStore.Start(ctx); err != nil {
		producer.Close()
		pool.Close()
		return err
	}
	photos := &devstore.Store{Dir: s.devstoreDir, BaseURL: s.devstoreURL, Crypto: crypto}
	svc := app.New(app.Deps{Objects: photos, Store: postgres.Store{Pool: pool}, State: driverstate.Store{Client: vk}, Risk: riskclient.New(safetyConn),
		Vendor: devvendor.NewLiveness(s.devLiveness), Identity: identityclient.New(identityConn), Crypto: crypto,
		Clock: clock.System{}, ParamSet: paramSet, RuleSet: ruleSet, Types: types, LivenessSecret: crypto.Index("liveness-draw")})

	accounts, err := kafkax.NewConsumer(ctx, s.kafka, kafkax.ConsumerOptions{
		Group: "driver-supply-identity", Topics: []string{events.TopicAccounts}, Name: service}, events.Accounts(svc))
	if err != nil {
		return err
	}
	trips, err := kafkax.NewConsumer(ctx, s.kafka, kafkax.ConsumerOptions{
		Group: "driver-supply-session", Topics: []string{events.TopicTripLifecycle}, Name: service}, events.Trips(svc))
	if err != nil {
		return err
	}
	debts, err := kafkax.NewConsumer(ctx, s.kafka, kafkax.ConsumerOptions{
		Group: "driver-supply-debt", Topics: []string{events.TopicAccountStatus}, Name: service}, events.Debt(svc))
	if err != nil {
		return err
	}
	safety, err := kafkax.NewConsumer(ctx, s.kafka, kafkax.ConsumerOptions{
		Group: "sup-safety", Topics: []string{events.TopicSafety}, Name: service}, events.Safety(svc))
	if err != nil {
		return err
	}

	verifier := &authn.Verifier{Issuer: s.tokenIssuer, Keys: &authn.KeySet{URL: s.jwksURL}, Deny: authn.ValkeyDeny{Client: vk}}
	srv := grpcx.NewServer(grpcx.ServerOptions{Service: "driver-supply.rh", Policy: rpcpolicy.For(service), Reflection: s.env == "local",
		Interceptors: []grpc.UnaryServerInterceptor{authn.UnaryServerInterceptor(verifier, nil), authn.SubjectInterceptor(rpcpolicy.SubjectsFor(service))}})
	supplyv1.RegisterDriverSupplyServiceServer(srv.Server, &grpcapi.Server{App: svc})
	paramsv1.RegisterParamsServiceServer(srv.Server, &params.Server{Store: paramStore})
	srv.Health.SetServingStatus(supplyv1.DriverSupplyService_ServiceDesc.ServiceName, healthpb.HealthCheckResponse_SERVING)
	ln, err := net.Listen("tcp", s.grpcAddr)
	if err != nil {
		return err
	}

	lc := run.New(0)
	lc.Go("params", paramStore.Run)
	lc.Go("service types", types.Run)
	admin, adminLn, err := lc.AdminServer(s.adminAddr)
	if err != nil {
		return err
	}
	lc.ReadyCheck(pool.Ping)
	lc.Go("grpc", func(context.Context) error { return srv.Serve(ln) })
	photoLn, err := net.Listen("tcp", s.devstoreAddr)
	if err != nil {
		return err
	}
	photoSrv := &http.Server{Handler: photos, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: time.Minute}
	lc.Go("photo store", func(context.Context) error {
		if err := photoSrv.Serve(photoLn); !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	})
	lc.Go("admin", func(context.Context) error { return admin.Serve(adminLn) })
	lc.Go("consumer accounts", accounts.Run)
	lc.Go("consumer trips", trips.Run)
	lc.Go("consumer debt", debts.Run)
	lc.Go("consumer safety", safety.Run)
	relay := &outbox.Relay{Pool: pool, Producer: producer, Source: service}
	lc.Go("outbox-relay", relay.Run)

	// The jobs stop before the pool closes, not with the other tasks after every step.
	jobsCtx, stopJobs := context.WithCancel(context.WithoutCancel(ctx))
	var jobs sync.WaitGroup
	job := func(name string, every time.Duration, fn func(context.Context) error) {
		jobs.Add(1)
		go func() {
			defer jobs.Done()
			_ = pgdb.Periodic(jobsCtx, pool, name, every, fn)
		}()
	}
	job("sweeper", s.sweepEvery, func(ctx context.Context) error { _, err := svc.Sweep(ctx); return err })
	job("document-expiry", s.expiryEvery, func(ctx context.Context) error { _, err := svc.ExpireDocuments(ctx); return err })
	job("unused-photos", time.Hour, func(ctx context.Context) error { _, err := svc.DeleteUnusedPhotos(ctx); return err })
	// Checks every 5 minutes whether a weekly service-type run is due (SVC-P-08).
	job("service-types", 5*time.Minute, func(ctx context.Context) error { _, err := svc.RunServiceTypes(ctx); return err })

	// Shutdown order (conventions §8).
	lc.OnStop("stop consuming", func(ctx context.Context) error {
		return errors.Join(accounts.Stop(ctx), trips.Stop(ctx), debts.Stop(ctx), safety.Stop(ctx))
	})
	lc.OnStop("drain rpcs", srv.Drain)
	lc.OnStop("photo store", photoSrv.Shutdown)
	lc.OnStop("stop jobs", func(context.Context) error { stopJobs(); jobs.Wait(); return nil })
	lc.OnStop("publish outbox", relay.Stop)
	lc.OnStop("flush producer", func(ctx context.Context) error { defer producer.Close(); return producer.Flush(ctx) })
	lc.OnStop("close clients", func(context.Context) error {
		vk.Close()
		return errors.Join(identityConn.Close(), pricingConn.Close(), safetyConn.Close())
	})
	lc.OnStop("close pool", func(context.Context) error { pool.Close(); return nil })
	lc.OnStop("admin", admin.Shutdown)
	lc.OnStop("flush telemetry", tel.Shutdown)

	slog.InfoContext(ctx, "driver-supply serving", "grpc", s.grpcAddr, "admin", s.adminAddr, "liveness", s.devLiveness)
	return lc.Run(ctx)
}
