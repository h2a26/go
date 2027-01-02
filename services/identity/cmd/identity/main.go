// Command identity runs the identity service (identity TSD).
//
//	identity serve     gRPC API, JWKS endpoint and outbox relay
//	identity migrate   apply the embedded schema migrations and exit
//
// Configuration is environment variables (deploy/local/.env.example lists them).
package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"time"

	"google.golang.org/grpc"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	identityv1 "github.com/h2a26/go/gen/rh/identity/v1"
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
	"github.com/h2a26/go/internal/valkeyx"
	"github.com/h2a26/go/services/identity/internal/adapters/devotp"
	"github.com/h2a26/go/services/identity/internal/adapters/edge"
	"github.com/h2a26/go/services/identity/internal/adapters/grpcapi"
	"github.com/h2a26/go/services/identity/internal/adapters/localcrypto"
	"github.com/h2a26/go/services/identity/internal/adapters/postgres"
	"github.com/h2a26/go/services/identity/internal/app"
	"github.com/h2a26/go/services/identity/internal/domain"
	"github.com/h2a26/go/services/identity/migrations"
)

const service = "identity"

// version is set at build time: -ldflags "-X main.version=$(git describe)".
var version = "dev"

func main() {
	if len(os.Args) != 2 || (os.Args[1] != "serve" && os.Args[1] != "migrate") {
		fmt.Fprintln(os.Stderr, "usage: identity serve|migrate")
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
		slog.ErrorContext(ctx, "identity exited", obs.Err(err))
		_ = tel.Shutdown(context.WithoutCancel(ctx))
		os.Exit(1)
	}
}

type settings struct {
	env            string
	databaseURL    string
	grpcAddr       string
	adminAddr      string
	httpAddr       string
	issuer         string
	jwksURL        string
	localSecret    string
	devOTP         string
	migrateOnStart bool
	kafka          kafkax.Config
	valkey         valkeyx.Config
}

func load() (settings, error) {
	e := config.FromOS()
	s := settings{
		env:         e.String("ENV", "local"),
		databaseURL: e.Required("IDENTITY_DATABASE_URL"),
		grpcAddr:    e.String("IDENTITY_GRPC_ADDR", ":9200"),
		adminAddr:   e.String("IDENTITY_ADMIN_ADDR", ":9201"),
		httpAddr:    e.String("IDENTITY_HTTP_ADDR", ":9202"),
		issuer:      e.String("IDENTITY_ISSUER", "http://localhost:9202"),
		localSecret: e.String("IDENTITY_LOCAL_SECRET", ""),
		devOTP:      e.String("IDENTITY_DEV_OTP", ""),
		kafka:       kafkax.ConfigFromEnv(e, service),
		valkey:      valkeyx.ConfigFromEnv(e),
	}
	s.jwksURL = e.String("IDENTITY_JWKS_URL", s.issuer+"/.well-known/jwks.json")
	s.migrateOnStart = e.Bool("IDENTITY_MIGRATE_ON_START", s.env == "local")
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
	s, err := load()
	if err != nil {
		return err
	}
	if s.env != "local" {
		// KMS field encryption and the notification OTP lane are not built yet; the local
		// key and the no-op sender must never hold real phone numbers.
		return errors.New("identity: only ENV=local is supported until the KMS and notification adapters exist")
	}
	secret, err := base64.StdEncoding.DecodeString(s.localSecret)
	if err != nil {
		return fmt.Errorf("identity: IDENTITY_LOCAL_SECRET must be base64: %w", err)
	}
	crypto, err := localcrypto.New(secret)
	if err != nil {
		return err
	}
	if s.devOTP != "" {
		slog.WarnContext(ctx, "fixed OTP code in use (IDENTITY_DEV_OTP); local only")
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
	keys := &postgres.Keys{Pool: pool, Crypto: crypto}
	if err := keys.Ensure(ctx); err != nil {
		pool.Close()
		return err
	}
	vk, err := valkeyx.Open(ctx, s.valkey)
	if err != nil {
		pool.Close()
		return err
	}
	producer, err := kafkax.NewProducer(ctx, s.kafka)
	if err != nil {
		vk.Close()
		pool.Close()
		return err
	}

	// Parameter sets (ADR-0018): seeded from the code defaults, then changed only through
	// ops-bff with four-eyes approval.
	paramStore := &params.Store{Pool: pool, Service: service, Clock: clock.System{}, Emit: params.Outbox(service)}
	paramSet := params.Register(paramStore, params.Def[domain.Params]{Name: service, FourEyes: true,
		Default: domain.DefaultParams, Validate: params.Validator(domain.Params.Validate),
	})
	if err := paramStore.Start(ctx); err != nil {
		producer.Close()
		vk.Close()
		pool.Close()
		return err
	}

	svc := app.New(app.Deps{Store: postgres.Store{Pool: pool}, Edge: edge.Edge{Client: vk}, Crypto: crypto, Signer: keys,
		Sender: devotp.Sender{}, Codes: devotp.Codes{Fixed: s.devOTP}, Clock: clock.System{}, ParamSet: paramSet,
		Issuer: s.issuer})

	// Identity verifies its own token where the caller acts for themselves: signing out, step-up, their name.
	// Other methods ignore the header: a refresh arrives with an expired access token.
	// The current JWKS is the fallback, so start-up does not depend on the HTTP endpoint.
	doc, err := keys.JWKS(ctx)
	if err != nil {
		return err
	}
	fallback, _ := json.Marshal(doc)
	verifier := &authn.Verifier{Issuer: s.issuer, Keys: &authn.KeySet{URL: s.jwksURL, Fallback: fallback},
		Deny: authn.ValkeyDeny{Client: vk}}

	srv := grpcx.NewServer(grpcx.ServerOptions{Service: "identity.rh", Policy: rpcpolicy.For(service), Reflection: s.env == "local",
		Interceptors: []grpc.UnaryServerInterceptor{claimsFor(authn.UnaryServerInterceptor(verifier, nil),
			identityv1.IdentityService_Logout_FullMethodName, identityv1.IdentityService_StartStepUp_FullMethodName,
			identityv1.IdentityService_CompleteStepUp_FullMethodName, identityv1.IdentityService_GetProfile_FullMethodName,
			identityv1.IdentityService_UpdateProfile_FullMethodName)}})
	identityv1.RegisterIdentityServiceServer(srv.Server, &grpcapi.Server{App: svc})
	paramsv1.RegisterParamsServiceServer(srv.Server, &params.Server{Store: paramStore})
	srv.Health.SetServingStatus(identityv1.IdentityService_ServiceDesc.ServiceName, healthpb.HealthCheckResponse_SERVING)
	ln, err := net.Listen("tcp", s.grpcAddr)
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.Handle("GET /.well-known/jwks.json", grpcapi.JWKS(keys.JWKS))
	web := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	webLn, err := net.Listen("tcp", s.httpAddr)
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
	lc.Go("jwks", func(context.Context) error { return web.Serve(webLn) })
	lc.Go("admin", func(context.Context) error { return admin.Serve(adminLn) })
	relay := &outbox.Relay{Pool: pool, Producer: producer, Source: service}
	lc.Go("outbox-relay", relay.Run)

	// Shutdown order (conventions §8).
	lc.OnStop("drain rpcs", srv.Drain)
	lc.OnStop("jwks", web.Shutdown)
	lc.OnStop("publish outbox", relay.Stop)
	lc.OnStop("flush producer", func(ctx context.Context) error { defer producer.Close(); return producer.Flush(ctx) })
	lc.OnStop("close valkey", func(context.Context) error { vk.Close(); return nil })
	lc.OnStop("close pool", func(context.Context) error { pool.Close(); return nil })
	lc.OnStop("admin", admin.Shutdown)
	lc.OnStop("flush telemetry", tel.Shutdown)

	slog.InfoContext(ctx, "identity serving", "grpc", s.grpcAddr, "jwks", s.httpAddr, "admin", s.adminAddr)
	return lc.Run(ctx)
}

// claimsFor applies in only to the named methods.
func claimsFor(in grpc.UnaryServerInterceptor, methods ...string) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
		for _, m := range methods {
			if info.FullMethod == m {
				return in(ctx, req, info, h)
			}
		}
		return h(ctx, req)
	}
}
