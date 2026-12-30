// Command rider-bff serves the rider app's HTTP API (BFF TSD §2.1).
//
//	rider-bff serve
//
// Configuration is environment variables (deploy/local/.env.example lists them).
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"

	"github.com/h2a26/go/gen/openapi/riderapi"
	supplyv1 "github.com/h2a26/go/gen/rh/driversupply/v1"
	identityv1 "github.com/h2a26/go/gen/rh/identity/v1"
	locationv1 "github.com/h2a26/go/gen/rh/location/v1"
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
	"github.com/h2a26/go/services/rider-bff/internal/api"
	"github.com/h2a26/go/services/rider-bff/internal/sharepage"
)

const service = "rider-bff"

// version is set at build time: -ldflags "-X main.version=$(git describe)".
var version = "dev"

func main() {
	if len(os.Args) < 2 || os.Args[1] != "serve" {
		fmt.Fprintln(os.Stderr, "usage: rider-bff serve")
		os.Exit(2)
	}
	ctx := context.Background()
	tel, err := obs.Setup(ctx, obs.ConfigFromEnv(service, version))
	if err != nil {
		fmt.Fprintln(os.Stderr, "telemetry:", err)
		os.Exit(1)
	}
	if err = serve(ctx, tel); err != nil {
		slog.ErrorContext(ctx, "rider-bff exited", obs.Err(err))
		_ = tel.Shutdown(context.WithoutCancel(ctx))
		os.Exit(1)
	}
	_ = tel.Shutdown(ctx)
}

func serve(ctx context.Context, tel *obs.Telemetry) error {
	if err := grpcx.SetupMesh(service); err != nil {
		return err
	}
	spec, err := riderapi.GetSpec()
	if err != nil {
		return err
	}
	s, err := appserver.Load(ctx, appserver.Options{Service: service, Prefix: "RIDER_BFF", Addr: ":8100", AdminAddr: ":8101",
		Role: bffkit.RoleRider, Spec: spec, Routes: api.Routes(),
		Deps: []string{"IDENTITY", "TRIP", "PRICING", "LOCATION", "SUPPLY", "PAYMENTS", "SAFETY", "MAPS"}})
	if err != nil {
		return err
	}
	// The SOS fallback topic (trust-safety TSD §6) is this BFF's only Kafka output.
	kcfg := kafkax.ConfigFromEnv(s.Env, service)
	mapURL := s.Env.String("RIDER_BFF_MAP_URL", "") // for the page behind a shared link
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
	safety := safetyv1.NewSafetyServiceClient(s.Conns["SAFETY"])
	a := api.New(api.Clients{
		Identity: identityv1.NewIdentityServiceClient(s.Conns["IDENTITY"]),
		Trip:     tripv1.NewTripServiceClient(s.Conns["TRIP"]),
		Pricing:  pricingv1.NewPricingServiceClient(s.Conns["PRICING"]),
		Location: locationv1.NewLocationServiceClient(s.Conns["LOCATION"]),
		Supply:   supplyv1.NewDriverSupplyServiceClient(s.Conns["SUPPLY"]),
		Payments: paymentsv1.NewPaymentsServiceClient(s.Conns["PAYMENTS"]),
		Safety:   safety,
		Maps:     mapsv1.NewMapsServiceClient(s.Conns["MAPS"]),
		SOS:      sos.Raiser{Safety: safety, Producer: producer, Source: "/" + service},
	}, s.Attestor)
	h, err := sharepage.Handler(api.Handler(s.Kit, a), mapURL)
	if err != nil {
		return err
	}
	return s.Run(ctx, tel, h)
}
