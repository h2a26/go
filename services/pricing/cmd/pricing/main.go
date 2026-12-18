// Command pricing runs the pricing service (pricing TSD).
//
//	pricing serve        gRPC API, consumers, surge leader, quote-surge refresh, outbox relay, orphan sweeper
//	pricing migrate      apply the embedded schema migrations and exit
//	pricing seed-promo   create an ACTIVE promo campaign (ENV=local only; see -h)
//
// Configuration is environment variables (deploy/local/.env.example lists them).
package main

import (
	"context"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	paramsv1 "github.com/h2a26/go/gen/rh/params/v1"
	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	"github.com/h2a26/go/internal/apperr"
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
	"github.com/h2a26/go/internal/svctypes"
	"github.com/h2a26/go/internal/valkeyx"
	"github.com/h2a26/go/services/pricing/internal/adapters/devmaps"
	"github.com/h2a26/go/services/pricing/internal/adapters/events"
	"github.com/h2a26/go/services/pricing/internal/adapters/geostore"
	"github.com/h2a26/go/services/pricing/internal/adapters/grpcapi"
	"github.com/h2a26/go/services/pricing/internal/adapters/locationclient"
	"github.com/h2a26/go/services/pricing/internal/adapters/mapsclient"
	"github.com/h2a26/go/services/pricing/internal/adapters/postgres"
	"github.com/h2a26/go/services/pricing/internal/adapters/signing"
	"github.com/h2a26/go/services/pricing/internal/app"
	"github.com/h2a26/go/services/pricing/internal/domain"
	"github.com/h2a26/go/services/pricing/internal/geo"
	"github.com/h2a26/go/services/pricing/migrations"
)

const service = "pricing"

// version is set at build time: -ldflags "-X main.version=$(git describe)".
var version = "dev"

func main() {
	if len(os.Args) < 2 || !slices.Contains([]string{"serve", "migrate", "seed-promo"}, os.Args[1]) {
		fmt.Fprintln(os.Stderr, "usage: pricing serve|migrate|seed-promo")
		os.Exit(2)
	}
	ctx := context.Background()
	tel, err := obs.Setup(ctx, obs.ConfigFromEnv(service, version))
	if err != nil {
		fmt.Fprintln(os.Stderr, "telemetry:", err)
		os.Exit(1)
	}
	switch os.Args[1] {
	case "migrate":
		err = migrate(ctx)
	case "seed-promo":
		err = seedPromo(ctx, os.Args[2:])
	default:
		err = serve(ctx, tel)
	}
	if err != nil {
		slog.ErrorContext(ctx, "pricing exited", obs.Err(err))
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
	signingSeed    string
	mapsAddr       string
	devRegions     int
	devConfidence  float64
	surgeEvery     time.Duration
	refreshEvery   time.Duration
	orphanEvery    time.Duration
	migrateOnStart bool
	kafka          kafkax.Config
	valkey         valkeyx.Config
}

func load() (settings, error) {
	e := config.FromOS()
	s := settings{
		env:           e.String("ENV", "local"),
		databaseURL:   e.Required("PRICING_DATABASE_URL"),
		grpcAddr:      e.String("PRICING_GRPC_ADDR", ":9500"),
		adminAddr:     e.String("PRICING_ADMIN_ADDR", ":9501"),
		locationAddr:  e.String("PRICING_LOCATION_ADDR", ""),
		mapsAddr:      e.String("PRICING_MAPS_ADDR", ""),
		signingSeed:   e.String("PRICING_SIGNING_SEED", ""),
		devRegions:    e.Int("PRICING_DEV_REGIONS", 6),
		devConfidence: e.Float("PRICING_DEV_ETA_CONFIDENCE", 0.8),
		surgeEvery:    e.Duration("PRICING_SURGE_EVERY", domain.DefaultParams().SurgeEvery),
		refreshEvery:  e.Duration("PRICING_SURGE_REFRESH", time.Second),
		orphanEvery:   e.Duration("PRICING_ORPHAN_SWEEP_EVERY", time.Minute),
		kafka:         kafkax.ConfigFromEnv(e, service),
		valkey:        valkeyx.ConfigFromEnv(e),
	}
	s.migrateOnStart = e.Bool("PRICING_MIGRATE_ON_START", s.env == "local")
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

// noSupply is the pickup-ETA source when PRICING_LOCATION_ADDR is empty: quotes carry no ETA.
type noSupply struct{}

func (noSupply) NearbySupply(context.Context, geo.Point, []string, int) (map[string][]geo.Point, error) {
	return nil, apperr.New(apperr.Unavailable, "", "location is not configured")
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
		// The local signing key must never price real rides, and fares need ETA models
		// fitted from test drives (maps TSD §12).
		return errors.New("pricing: only ENV=local is supported until KMS keys and fitted ETA models exist")
	}
	signer, err := signerFrom(s.signingSeed)
	if err != nil {
		return err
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
	keys := &postgres.Keys{Pool: pool}
	if err := keys.Register(ctx, signer.Kid(), signer.Public(), time.Now().UTC()); err != nil {
		return fail(err)
	}
	vk, err := valkeyx.Open(ctx, s.valkey)
	if err != nil {
		return fail(err)
	}
	closers = append(closers, func() error { vk.Close(); return nil })
	var supply app.Supply = noSupply{}
	if s.locationAddr != "" {
		conn, err := grpcx.Dial(s.locationAddr, grpcx.ClientOptions{})
		if err != nil {
			return fail(err)
		}
		closers = append(closers, conn.Close)
		supply = locationclient.New(conn)
	}
	producer, err := kafkax.NewProducer(ctx, s.kafka)
	if err != nil {
		return fail(err)
	}
	closers = append(closers, func() error { producer.Close(); return nil })
	var mapsPort app.Maps = devmaps.Maps{Cities: []devmaps.City{devmaps.KUL}, Regions: s.devRegions, Confidence: s.devConfidence}
	if s.mapsAddr != "" {
		conn, err := grpcx.Dial(s.mapsAddr, grpcx.ClientOptions{})
		if err != nil {
			return fail(err)
		}
		closers = append(closers, conn.Close)
		mapsPort = mapsclient.New(conn)
	}

	store := geostore.Store{Client: vk}
	// Parameter sets (ADR-0018): seeded from the code defaults, then changed only through
	// ops-bff with four-eyes approval.
	paramStore := &params.Store{Pool: pool, Service: service, Clock: clock.System{}, Emit: params.Outbox(service)}
	paramSet := params.Register(paramStore, params.Def[domain.Params]{Name: service, FourEyes: true,
		Default: domain.DefaultParams, Validate: params.Validator(domain.Params.Validate),
		Stamp:    func(p *domain.Params, v params.Version) { p.Version = v.Ref },
		Override: s.override,
	})
	// The service type registry (ADR-0020 r2, SVC-P-11): append-only, so a change is
	// checked against the active version as well.
	registrySet := params.Register(paramStore, params.Def[svctypes.Registry]{Name: svctypes.SetName, FourEyes: true,
		Default:  svctypes.Default,
		Validate: params.Validator(func(r svctypes.Registry) error { return r.Validate(nil) }),
		Change:   func(active, next svctypes.Registry) error { return next.Validate(&active) },
		Stamp:    func(r *svctypes.Registry, v params.Version) { r.Version = v.Ref },
	})
	// The service-type catalog (ADR-0020) is checked against the fares in force, and a
	// proposal against the registry.
	catalogSet := params.Register(paramStore, params.Def[domain.Catalog]{Name: service + ".catalog", FourEyes: true,
		Default:  domain.DefaultCatalog,
		Validate: params.Validator(func(c domain.Catalog) error { return c.Validate(paramSet.Value()) }),
		Change:   func(_, next domain.Catalog) error { return next.CheckTypes(registrySet.Value()) },
		Stamp:    func(c *domain.Catalog, v params.Version) { c.Version = v.Ref },
	})
	if err := paramStore.Start(ctx); err != nil {
		return fail(err)
	}
	svc := app.New(app.Deps{
		Maps:   mapsPort,
		Supply: supply, Quotes: store, Surges: store, Events: events.Surge{Producer: producer, Source: service},
		Promos: postgres.Promos{Pool: pool}, PromoBlocks: postgres.Promos{Pool: pool}, Vouchers: postgres.Vouchers{Pool: pool}, VoucherCache: store, CarryCache: store, Signer: signer, Keys: keys, Tolls: &postgres.Tolls{Pool: pool},
		Clock: clock.System{}, ParamSet: paramSet, ParamsVersion: versionOf(paramSet), CatalogSet: catalogSet, RegistrySet: registrySet,
	})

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
	}{
		{"demand", kafkax.ConsumerOptions{Group: "prc-demand", Topics: []string{events.TopicTripLifecycle, events.TopicOffers},
			Name: "pricing-demand"}, events.Demand(svc)},
		{"promo", kafkax.ConsumerOptions{Group: "prc-promo", Topics: []string{events.TopicTripLifecycle, events.TopicSafety},
			Name: "pricing-promo"},
			events.Promo(svc)},
		{"voucher", kafkax.ConsumerOptions{Group: "prc-voucher", Topics: []string{events.TopicCharges, events.TopicPayouts, events.TopicTripLifecycle},
			Name: "pricing-voucher"}, events.Voucher(svc)},
		{"carry", kafkax.ConsumerOptions{Group: "prc-carry", Topics: []string{events.TopicAccount}, Name: "pricing-carry"},
			events.Carry(svc)},
	} {
		cons, err := kafkax.NewConsumer(ctx, s.kafka, c.opts, c.handler)
		if err != nil {
			return fail(err)
		}
		lc.Go("consumer "+c.name, cons.Run)
		stops = append(stops, cons.Stop)
	}
	relay := &outbox.Relay{Pool: pool, Producer: producer, Source: service}
	lc.Go("outbox-relay", relay.Run)

	// Jobs stop before the clients close, not with the other tasks after every step.
	jobsCtx, stopJobs := context.WithCancel(context.WithoutCancel(ctx))
	var jobs sync.WaitGroup
	job := func(fn func(context.Context) error) {
		jobs.Add(1)
		go func() { defer jobs.Done(); _ = fn(jobsCtx) }()
	}
	// Every pod: keep the quoting copy of the surge maps current.
	job(func(ctx context.Context) error {
		t := time.NewTicker(s.refreshEvery)
		defer t.Stop()
		for {
			if err := svc.RefreshSurge(ctx); err != nil && ctx.Err() == nil {
				slog.WarnContext(ctx, "surge refresh failed", obs.Err(err))
			}
			select {
			case <-ctx.Done():
				return nil
			case <-t.C:
			}
		}
	})
	// One elected pod per city computes its surge (TSD §5.4).
	// Cities added by a later parameter version get their surge job at the next restart.
	for _, city := range slices.Sorted(maps.Keys(paramSet.Value().Cities)) {
		job(func(ctx context.Context) error {
			return valkeyx.Periodic(ctx, vk, "pricing:surge:"+city, s.surgeEvery, func(ctx context.Context) error {
				r, err := svc.ComputeSurge(ctx, city)
				if err == nil && !r.Skipped {
					slog.InfoContext(ctx, "surge computed", obs.City(city), "surging", r.Surging, "changed", r.Changed)
				}
				return err
			})
		})
	}
	job(func(ctx context.Context) error {
		return pgdb.Periodic(ctx, pool, "pricing:promo-orphans", s.orphanEvery, func(ctx context.Context) error {
			_, err := svc.ReleaseOrphans(ctx)
			return err
		})
	})

	job(func(ctx context.Context) error {
		return pgdb.Periodic(ctx, pool, "pricing:voucher-expiry", s.orphanEvery, func(ctx context.Context) error {
			_, err := svc.ExpireVouchers(ctx)
			return err
		})
	})

	srv := grpcx.NewServer(grpcx.ServerOptions{Service: "pricing.rh", Policy: rpcpolicy.For(service),
		Interceptors: authn.ServerInterceptors(config.FromOS(), "PRICING", nil, rpcpolicy.SubjectsFor(service)), Reflection: s.env == "local"})
	pricingv1.RegisterPricingServiceServer(srv.Server, &grpcapi.Server{App: svc})
	paramsv1.RegisterParamsServiceServer(srv.Server, &params.Server{Store: paramStore})
	srv.Health.SetServingStatus(pricingv1.PricingService_ServiceDesc.ServiceName, healthpb.HealthCheckResponse_SERVING)
	ln, err := net.Listen("tcp", s.grpcAddr)
	if err != nil {
		stopJobs()
		return fail(err)
	}
	lc.Go("grpc", func(context.Context) error { return srv.Serve(ln) })

	// Shutdown order (conventions §8).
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

	slog.InfoContext(ctx, "pricing serving", "grpc", s.grpcAddr, "admin", s.adminAddr, "kid", signer.Kid(),
		"params", paramSet.Value().Version, "location", s.locationAddr != "")
	return lc.Run(ctx)
}

// signerFrom returns the local signing key: from PRICING_SIGNING_SEED (base64, 32 bytes),
// or a new one per start, which trip learns through GetQuoteKeys.
func signerFrom(seed string) (*signing.Signer, error) {
	if seed == "" {
		return signing.Generate()
	}
	b, err := base64.StdEncoding.DecodeString(seed)
	if err != nil {
		return nil, fmt.Errorf("pricing: PRICING_SIGNING_SEED must be base64: %w", err)
	}
	return signing.FromSeed(b)
}

func seedPromo(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("seed-promo", flag.ContinueOnError)
	code := fs.String("code", "", "promo code (required)")
	kind := fs.String("kind", domain.PromoFixed, "PERCENT or FIXED")
	value := fs.Int64("value", 500, "percent, or sen for FIXED")
	capMinor := fs.Int64("cap", 0, "most a PERCENT promo takes off, sen; 0 = no cap")
	budget := fs.Int64("budget", 100_000, "campaign budget, sen")
	uses := fs.Int("uses", 1, "uses per rider")
	days := fs.Int("days", 30, "days the campaign runs from now")
	cities := fs.String("cities", "KUL", "comma-separated cities; empty = any")
	tiers := fs.String("tiers", "", "comma-separated tiers; empty = any")
	if err := fs.Parse(args); err != nil {
		return err
	}
	s, err := load()
	if err != nil {
		return err
	}
	if s.env != "local" {
		return errors.New("pricing: seed-promo is for ENV=local; campaigns need four-eyes approval elsewhere")
	}
	if *code == "" {
		return errors.New("pricing: -code is required")
	}
	if *kind != domain.PromoPercent && *kind != domain.PromoFixed {
		return fmt.Errorf("pricing: -kind must be %s or %s", domain.PromoPercent, domain.PromoFixed)
	}
	pool, err := pgdb.Open(ctx, s.databaseURL, pgdb.Options{MaxConns: 2})
	if err != nil {
		return err
	}
	defer pool.Close()
	split := func(v string) []string {
		if v == "" {
			return nil
		}
		return strings.Split(v, ",")
	}
	now := time.Now().UTC()
	id, err := postgres.Promos{Pool: pool}.CreateCampaign(ctx, domain.Campaign{Code: *code, Kind: *kind, Value: *value,
		CapMinor: *capMinor, Cities: split(*cities), Tiers: split(*tiers), UsesPerRider: *uses, BudgetMinor: *budget,
		StartsAt: now.Add(-time.Minute), EndsAt: now.AddDate(0, 0, *days)}, "seed-promo")
	if err != nil {
		return err
	}
	fmt.Printf("campaign %s code %s\n", id, *code)
	return nil
}

// override applies the local knobs that are set in the environment over every loaded
// parameter version (params.Def.Override); pricing serves ENV=local only.
func (s settings) override(p *domain.Params) {
	if _, ok := os.LookupEnv("PRICING_SURGE_EVERY"); ok {
		p.SurgeEvery = s.surgeEvery
	}
}

// versionOf finds the parameter version a quote recorded: a stored version
// ("pricing@/v3"), or one of the in-code versions quotes carried before the store.
func versionOf(set *params.Set[domain.Params]) func(context.Context, string) (domain.Params, error) {
	return func(ctx context.Context, v string) (domain.Params, error) {
		if _, _, _, err := params.ParseRef(v); err != nil {
			return domain.ParamsVersion(v)
		}
		return set.AtRef(ctx, v)
	}
}
