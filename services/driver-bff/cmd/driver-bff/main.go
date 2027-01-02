// Command driver-bff serves the driver app's HTTP API (BFF TSD §2.2).
//
//	driver-bff serve
//
// Configuration is environment variables (deploy/local/.env.example lists them).
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"

	"github.com/h2a26/go/gen/openapi/driverapi"
	dispatchv1 "github.com/h2a26/go/gen/rh/dispatch/v1"
	supplyv1 "github.com/h2a26/go/gen/rh/driversupply/v1"
	identityv1 "github.com/h2a26/go/gen/rh/identity/v1"
	ledgerv1 "github.com/h2a26/go/gen/rh/ledger/v1"
	mapsv1 "github.com/h2a26/go/gen/rh/maps/v1"
	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	safetyv1 "github.com/h2a26/go/gen/rh/safety/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/bffkit"
	"github.com/h2a26/go/internal/bffkit/appserver"
	"github.com/h2a26/go/internal/bffkit/sos"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/internal/kafkax"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/services/driver-bff/internal/api"
)

const service = "driver-bff"

// version is set at build time: -ldflags "-X main.version=$(git describe)".
var version = "dev"

func main() {
	if len(os.Args) < 2 || os.Args[1] != "serve" {
		fmt.Fprintln(os.Stderr, "usage: driver-bff serve")
		os.Exit(2)
	}
	ctx := context.Background()
	tel, err := obs.Setup(ctx, obs.ConfigFromEnv(service, version))
	if err != nil {
		fmt.Fprintln(os.Stderr, "telemetry:", err)
		os.Exit(1)
	}
	if err = serve(ctx, tel); err != nil {
		slog.ErrorContext(ctx, "driver-bff exited", obs.Err(err))
		_ = tel.Shutdown(context.WithoutCancel(ctx))
		os.Exit(1)
	}
	_ = tel.Shutdown(ctx)
}

func serve(ctx context.Context, tel *obs.Telemetry) error {
	if err := grpcx.SetupMesh(service); err != nil {
		return err
	}
	spec, err := driverapi.GetSpec()
	if err != nil {
		return err
	}
	s, err := appserver.Load(ctx, appserver.Options{Service: service, Prefix: "DRIVER_BFF", Addr: ":8200", AdminAddr: ":8201",
		Role: bffkit.RoleDriver, Spec: spec, Routes: api.Routes(),
		Deps: []string{"IDENTITY", "TRIP", "PRICING", "DISPATCH", "SUPPLY", "LEDGER", "SAFETY", "PAYMENTS", "MAPS"}})
	if err != nil {
		return err
	}
	// The SOS fallback topic (trust-safety TSD §6) is this BFF's only Kafka output.
	kcfg := kafkax.ConfigFromEnv(s.Env, service)
	if err := s.Env.Err(); err != nil {
		return err
	}
	producer, err := kafkax.NewProducer(ctx, kcfg)
	if err != nil {
		return err
	}
	s.OnClose("flush sos producer", func(ctx context.Context) error {
		err := producer.Flush(ctx)
		producer.Close()
		return err
	})
	a := api.New(api.Clients{
		Identity: identityv1.NewIdentityServiceClient(s.Conns["IDENTITY"]),
		Trip:     tripv1.NewTripServiceClient(s.Conns["TRIP"]),
		Pricing:  pricingv1.NewPricingServiceClient(s.Conns["PRICING"]),
		Dispatch: dispatchv1.NewDispatchServiceClient(s.Conns["DISPATCH"]),
		Supply:   supplyv1.NewDriverSupplyServiceClient(s.Conns["SUPPLY"]),
		Ledger:   ledgerv1.NewLedgerServiceClient(s.Conns["LEDGER"]),
		Payments: paymentsv1.NewPaymentsServiceClient(s.Conns["PAYMENTS"]),
		Safety:   safetyv1.NewSafetyServiceClient(s.Conns["SAFETY"]),
		Maps:     mapsv1.NewMapsServiceClient(s.Conns["MAPS"]),
		SOS: sos.Raiser{Safety: safetyv1.NewSafetyServiceClient(s.Conns["SAFETY"]), Producer: producer,
			Source: "/" + service},
	}, s.Attestor)
	return s.Run(ctx, tel, api.Handler(s.Kit, a))
}
