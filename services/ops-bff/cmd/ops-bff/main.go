// Command ops-bff serves the ops console's HTTP API (BFF TSD §2.3): staff sign in through
// the company IdP, and every write is audited before it is sent.
//
//	ops-bff serve
//
// Configuration is environment variables (deploy/local/.env.example lists them).
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/valkey-io/valkey-go"

	"github.com/h2a26/go/gen/openapi/opsapi"
	dispatchv1 "github.com/h2a26/go/gen/rh/dispatch/v1"
	supplyv1 "github.com/h2a26/go/gen/rh/driversupply/v1"
	ledgerv1 "github.com/h2a26/go/gen/rh/ledger/v1"
	paramsv1 "github.com/h2a26/go/gen/rh/params/v1"
	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	safetyv1 "github.com/h2a26/go/gen/rh/safety/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/bffkit"
	"github.com/h2a26/go/internal/bffkit/appserver"
	"github.com/h2a26/go/internal/config"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/internal/kafkax"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/services/ops-bff/internal/api"
	"github.com/h2a26/go/services/ops-bff/internal/audit"
	"github.com/h2a26/go/services/ops-bff/internal/staff"
)

const service = "ops-bff"

// version is set at build time: -ldflags "-X main.version=$(git describe)".
var version = "dev"

func main() {
	if len(os.Args) < 2 || os.Args[1] != "serve" {
		fmt.Fprintln(os.Stderr, "usage: ops-bff serve")
		os.Exit(2)
	}
	ctx := context.Background()
	tel, err := obs.Setup(ctx, obs.ConfigFromEnv(service, version))
	if err != nil {
		fmt.Fprintln(os.Stderr, "telemetry:", err)
		os.Exit(1)
	}
	if err = serve(ctx, tel); err != nil {
		slog.ErrorContext(ctx, "ops-bff exited", obs.Err(err))
		_ = tel.Shutdown(context.WithoutCancel(ctx))
		os.Exit(1)
	}
	_ = tel.Shutdown(ctx)
}

func serve(ctx context.Context, tel *obs.Telemetry) error {
	if err := grpcx.SetupMesh(service); err != nil {
		return err
	}
	spec, err := opsapi.GetSpec()
	if err != nil {
		return err
	}
	var sessions staff.Store
	s, err := appserver.Load(ctx, appserver.Options{Service: service, Prefix: "OPS_BFF", Addr: ":8300", AdminAddr: ":8301",
		Spec: spec, Routes: api.Routes(), NoVersionGate: true,
		Classes: map[string]bffkit.Class{
			"default": {User: bffkit.Limit{N: 300, Per: time.Minute}, IP: bffkit.Limit{N: 3000, Per: time.Minute}},
			"login":   {IP: bffkit.Limit{N: 30, Per: time.Minute}},
		},
		Deps: []string{"TRIP", "SUPPLY", "DISPATCH", "PRICING", "PAYMENTS", "MAPS", "IDENTITY", "SAFETY", "LEDGER"},
		Auth: func(_ *config.Env, vk valkey.Client) (bffkit.Authenticator, error) {
			sessions = staff.Store{VK: vk}
			return staff.Auth{Store: sessions}, nil
		}})
	if err != nil {
		return err
	}
	e := s.Env
	idp := &staff.IdP{
		Issuer:       e.String("OPS_BFF_OIDC_ISSUER", "http://localhost:8400"),
		ClientID:     e.String("OPS_BFF_OIDC_CLIENT_ID", "ops-console"),
		ClientSecret: e.String("OPS_BFF_OIDC_CLIENT_SECRET", ""),
		RedirectURL:  e.String("OPS_BFF_OIDC_REDIRECT_URL", "http://localhost:8300/v1/auth/callback"),
	}
	console := e.String("OPS_BFF_CONSOLE_URL", "")
	kcfg := kafkax.ConfigFromEnv(e, service)
	if err := e.Err(); err != nil {
		return err
	}
	producer, err := kafkax.NewProducer(ctx, kcfg)
	if err != nil {
		return err
	}
	a := &api.API{
		Clients: api.Clients{
			Trip:     tripv1.NewTripServiceClient(s.Conns["TRIP"]),
			Supply:   supplyv1.NewDriverSupplyServiceClient(s.Conns["SUPPLY"]),
			Dispatch: dispatchv1.NewDispatchServiceClient(s.Conns["DISPATCH"]),
			Pricing:  pricingv1.NewPricingServiceClient(s.Conns["PRICING"]),
			Payments: paymentsv1.NewPaymentsServiceClient(s.Conns["PAYMENTS"]),
			Safety:   safetyv1.NewSafetyServiceClient(s.Conns["SAFETY"]),
			Ledger:   ledgerv1.NewLedgerServiceClient(s.Conns["LEDGER"]),
			Params: map[string]paramsv1.ParamsServiceClient{
				"trip":          paramsv1.NewParamsServiceClient(s.Conns["TRIP"]),
				"driver-supply": paramsv1.NewParamsServiceClient(s.Conns["SUPPLY"]),
				"dispatch":      paramsv1.NewParamsServiceClient(s.Conns["DISPATCH"]),
				"pricing":       paramsv1.NewParamsServiceClient(s.Conns["PRICING"]),
				"payments":      paramsv1.NewParamsServiceClient(s.Conns["PAYMENTS"]),
				"maps":          paramsv1.NewParamsServiceClient(s.Conns["MAPS"]),
				"identity":      paramsv1.NewParamsServiceClient(s.Conns["IDENTITY"]),
				"trust-safety":  paramsv1.NewParamsServiceClient(s.Conns["SAFETY"]),
				"ledger":        paramsv1.NewParamsServiceClient(s.Conns["LEDGER"]),
			},
		},
		IdP: idp, Sessions: sessions, ConsoleURL: console,
		Audit: audit.Kafka{Client: producer, Source: "/" + service},
	}
	s.OnClose("flush audit producer", func(ctx context.Context) error {
		err := producer.Flush(ctx)
		producer.Close()
		return err
	})
	return s.Run(ctx, tel, api.Handler(s.Kit, a))
}
