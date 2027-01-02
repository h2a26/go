// Command maps runs the maps service (maps TSD): routes, ETA matrices and map matching over
// Valhalla, place search over Photon, and the zone index.
//
//	maps serve                 gRPC API
//	maps migrate               apply the embedded schema migrations and exit
//	maps import-tolls FILE     upsert toll plazas from a CSV (id,highway,osm_way_ids,system[,lat,lng])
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

	mapsv1 "github.com/h2a26/go/gen/rh/maps/v1"
	paramsv1 "github.com/h2a26/go/gen/rh/params/v1"
	"github.com/h2a26/go/internal/clock"
	"github.com/h2a26/go/internal/config"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/internal/kafkax"
	"github.com/h2a26/go/internal/mapmatch"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/internal/params"
	"github.com/h2a26/go/internal/pgdb"
	"github.com/h2a26/go/internal/rpcpolicy"
	"github.com/h2a26/go/internal/run"
	"github.com/h2a26/go/internal/valhalla"
	"github.com/h2a26/go/internal/valkeyx"
	"github.com/h2a26/go/services/maps/internal/adapters"
	"github.com/h2a26/go/services/maps/internal/app"
	"github.com/h2a26/go/services/maps/internal/grpcapi"
	"github.com/h2a26/go/services/maps/internal/photon"
	"github.com/h2a26/go/services/maps/internal/store"
	"github.com/h2a26/go/services/maps/internal/zones"
	"github.com/h2a26/go/services/maps/migrations"
)

const service = "maps"

// version is set at build time: -ldflags "-X main.version=$(git describe)".
var version = "dev"

func main() {
	if len(os.Args) < 2 || (os.Args[1] != "serve" && os.Args[1] != "migrate" && os.Args[1] != "import-tolls") ||
		(os.Args[1] == "import-tolls") != (len(os.Args) == 3) {
		fmt.Fprintln(os.Stderr, "usage: maps serve|migrate|import-tolls FILE")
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
	case "import-tolls":
		err = importTolls(ctx, os.Args[2])
	default:
		err = serve(ctx, tel)
	}
	if err != nil {
		slog.ErrorContext(ctx, "maps exited", obs.Err(err))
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
	valhallaURL    string
	photonURL      string
	migrateOnStart bool
	seedLocal      bool
	devRegions     int
	reloadEvery    time.Duration
	kafka          kafkax.Config
	valkey         valkeyx.Config
}

func load() (settings, error) {
	e := config.FromOS()
	s := settings{
		env:         e.String("ENV", "local"),
		databaseURL: e.Required("MAPS_DATABASE_URL"),
		grpcAddr:    e.String("MAPS_GRPC_ADDR", ":9920"),
		adminAddr:   e.String("MAPS_ADMIN_ADDR", ":9921"),
		valhallaURL: e.String("MAPS_VALHALLA_URL", "http://localhost:8002"),
		photonURL:   e.String("MAPS_PHOTON_URL", "http://localhost:2322"),
		devRegions:  e.Int("MAPS_DEV_REGIONS", 6),
		reloadEvery: e.Duration("MAPS_RELOAD_EVERY", time.Minute),
		kafka:       kafkax.ConfigFromEnv(e, service),
		valkey:      valkeyx.ConfigFromEnv(e),
	}
	s.migrateOnStart = e.Bool("MAPS_MIGRATE_ON_START", s.env == "local")
	s.seedLocal = e.Bool("MAPS_SEED_LOCAL", s.env == "local")
	return s, e.Err()
}

func open(ctx context.Context, s settings, conns int32) (store.Store, func(), error) {
	pool, err := pgdb.Open(ctx, s.databaseURL, pgdb.Options{MaxConns: conns})
	if err != nil {
		return store.Store{}, nil, err
	}
	return store.Store{Pool: pool}, pool.Close, nil
}

func migrate(ctx context.Context) error {
	s, err := load()
	if err != nil {
		return err
	}
	st, done, err := open(ctx, s, 2)
	if err != nil {
		return err
	}
	defer done()
	return pgdb.Migrate(ctx, st.Pool, migrations.FS, ".")
}

func importTolls(ctx context.Context, path string) error {
	s, err := load()
	if err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	st, done, err := open(ctx, s, 2)
	if err != nil {
		return err
	}
	defer done()
	n, err := st.ImportTolls(ctx, f)
	if err == nil {
		slog.InfoContext(ctx, "toll plazas imported", "plazas", n)
	}
	return err
}

// loadData reads the zone index and toll plazas.
func loadData(ctx context.Context, st store.Store) (app.Data, error) {
	d, err := st.Load(ctx)
	if err != nil {
		return app.Data{}, err
	}
	plazas, err := st.TollPlazas(ctx)
	if err != nil {
		return app.Data{}, err
	}
	tolls, err := mapmatch.NewTolls(plazas)
	if err != nil {
		return app.Data{}, err
	}
	return app.Data{Index: zones.New(d), Tolls: tolls}, nil
}

// tileVersion names the tile set from Valhalla's /status: when its tiles were built.
func tileVersion(ctx context.Context, v *valhalla.Client) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	st, err := v.Status(ctx)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("osm-my-%s-valhalla-%s", time.Unix(st.TilesetLastModified, 0).UTC().Format("20060102T1504Z"), st.Version), nil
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
		// Pickup points, the tile pipeline and canary and ETA models are not built
		// yet (maps TSD §12).
		return errors.New("maps: only ENV=local is supported")
	}
	st, closePool, err := open(ctx, s, 10)
	if err != nil {
		return err
	}
	if s.migrateOnStart {
		if err := pgdb.Migrate(ctx, st.Pool, migrations.FS, "."); err != nil {
			closePool()
			return err
		}
	}
	if s.seedLocal {
		if ok, err := st.SeedLocal(ctx, store.LocalCity{Regions: s.devRegions}); err != nil {
			closePool()
			return err
		} else if ok {
			slog.InfoContext(ctx, "local city seeded", "city", "KUL", "regions", s.devRegions)
		}
	}
	data, err := loadData(ctx, st)
	if err != nil {
		closePool()
		return err
	}
	producer, err := kafkax.NewProducer(ctx, s.kafka)
	if err != nil {
		closePool()
		return err
	}
	vk, err := valkeyx.Open(ctx, s.valkey)
	if err != nil {
		producer.Close()
		closePool()
		return err
	}
	// Parameter sets (ADR-0018): seeded from the code defaults, then changed only through
	// ops-bff. They tune times and routes, not money, so one person may change them.
	paramStore := &params.Store{Pool: st.Pool, Service: service, Clock: clock.System{}, Emit: nil}
	paramSet := params.Register(paramStore, params.Def[app.Params]{Name: service, FourEyes: false,
		Default: app.DefaultParams, Validate: params.Validator(app.Params.Validate),
	})
	if err := paramStore.Start(ctx); err != nil {
		producer.Close()
		closePool()
		return err
	}
	vh := valhalla.NewClient(s.valhallaURL, 64)
	svc := app.New(&app.Service{Valhalla: vh, Cache: adapters.Cache{Client: vk}, Events: &adapters.Events{Producer: producer, Source: service},
		Search: photon.NewClient(s.photonURL, 64), Places: st, ParamSet: paramSet, Clock: clock.System{}}, data)
	if v, err := tileVersion(ctx, vh); err != nil {
		slog.WarnContext(ctx, "Valhalla unreachable at start: routes fall back to straight lines until it answers", obs.Err(err))
	} else {
		svc.SetTileVersion(v)
	}

	srv := grpcx.NewServer(grpcx.ServerOptions{Service: "maps.rh", Policy: rpcpolicy.For(service), Reflection: s.env == "local"})
	mapsv1.RegisterMapsServiceServer(srv.Server, &grpcapi.Server{App: svc})
	paramsv1.RegisterParamsServiceServer(srv.Server, &params.Server{Store: paramStore})
	srv.Health.SetServingStatus(mapsv1.MapsService_ServiceDesc.ServiceName, healthpb.HealthCheckResponse_SERVING)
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
	// Ready without Valhalla or Photon: routes and matrices degrade to straight lines, search to
	// the rider's own places (TSD §6).
	lc.ReadyCheck(st.Pool.Ping)
	lc.Go("grpc", func(context.Context) error { return srv.Serve(ln) })
	lc.Go("admin", func(context.Context) error { return admin.Serve(adminLn) })
	// Zones and tolls reload on a timer until ZonesActivated exists (TSD §4); every pod
	// reloads, so this is not leader-elected.
	lc.Go("reload", func(ctx context.Context) error {
		t := time.NewTicker(s.reloadEvery)
		defer t.Stop()
		last := data.Index.Version()
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-t.C:
			}
			if v, err := tileVersion(ctx, vh); err == nil {
				svc.SetTileVersion(v)
			}
			d, err := loadData(ctx, st)
			if err != nil {
				slog.WarnContext(ctx, "zone reload failed; serving the previous index", obs.Err(err))
				continue
			}
			svc.SetData(d)
			if v := d.Index.Version(); v != last {
				slog.InfoContext(ctx, "zones reloaded", "zones_version", v)
				last = v
			}
		}
	})

	lc.OnStop("drain rpcs", srv.Drain)
	lc.OnStop("flush producer", func(ctx context.Context) error { defer producer.Close(); return producer.Flush(ctx) })
	lc.OnStop("close valkey", func(context.Context) error { vk.Close(); return nil })
	lc.OnStop("close pool", func(context.Context) error { closePool(); return nil })
	lc.OnStop("admin", admin.Shutdown)
	lc.OnStop("flush telemetry", tel.Shutdown)

	slog.InfoContext(ctx, "maps serving", "grpc", s.grpcAddr, "admin", s.adminAddr, "valhalla", s.valhallaURL,
		"zones_version", data.Index.Version())
	return lc.Run(ctx)
}
