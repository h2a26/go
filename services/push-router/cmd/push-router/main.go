// Command push-router delivers device.outbound.v1 to the apps through the gateway pods
// (device-gateway TSD §4).
//
//	push-router serve
//
// Configuration is environment variables (deploy/local/.env.example lists them).
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/h2a26/go/internal/clock"
	"github.com/h2a26/go/internal/config"
	"github.com/h2a26/go/internal/edge"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/internal/kafkax"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/internal/rpcpolicy"
	"github.com/h2a26/go/internal/run"
	"github.com/h2a26/go/internal/valkeyx"
	"github.com/h2a26/go/services/push-router/internal/adapters"
	"github.com/h2a26/go/services/push-router/internal/router"
)

const service = "push-router"

// version is set at build time: -ldflags "-X main.version=$(git describe)".
var version = "dev"

func main() {
	if len(os.Args) < 2 || os.Args[1] != "serve" {
		fmt.Fprintln(os.Stderr, "usage: push-router serve")
		os.Exit(2)
	}
	ctx := context.Background()
	tel, err := obs.Setup(ctx, obs.ConfigFromEnv(service, version))
	if err != nil {
		fmt.Fprintln(os.Stderr, "telemetry:", err)
		os.Exit(1)
	}
	if err = serve(ctx, tel); err != nil {
		slog.ErrorContext(ctx, "push-router exited", obs.Err(err))
		_ = tel.Shutdown(context.WithoutCancel(ctx))
		os.Exit(1)
	}
	_ = tel.Shutdown(ctx)
}

func serve(ctx context.Context, tel *obs.Telemetry) error {
	if err := grpcx.SetupMesh(service); err != nil {
		return err
	}
	kafkax.UseProducers(rpcpolicy.EventProducers)
	e := config.FromOS()
	if e.String("ENV", "local") != "local" {
		// Pushes that wake a phone are only logged until the notification service exists.
		return errors.New("push-router: only ENV=local is supported")
	}
	adminAddr := e.String("PUSH_ADMIN_ADDR", ":9801")
	linger := e.Duration("PUSH_LINGER", 5*time.Millisecond)
	kcfg := kafkax.ConfigFromEnv(e, service)
	vcfg := valkeyx.ConfigFromEnv(e)
	if err := e.Err(); err != nil {
		return err
	}
	vk, err := valkeyx.Open(ctx, vcfg)
	if err != nil {
		return err
	}
	gws := &adapters.Gateways{}
	batcher := &router.Batcher{Gateways: gws, Linger: linger}
	rt := router.New(edge.Store{Client: vk}, batcher, adapters.LogWaker{}, clock.System{})
	// DriverPosition makes this a high-rate topic: records log at DEBUG, the router logs
	// must-see messages itself.
	cons, err := kafkax.NewConsumer(ctx, kcfg, kafkax.ConsumerOptions{Group: "push-router", Topics: []string{adapters.TopicOutbound},
		Name: "push-router", Quiet: true}, adapters.Outbound(rt))
	if err != nil {
		vk.Close()
		return err
	}

	lc := run.New(0)
	admin, adminLn, err := lc.AdminServer(adminAddr)
	if err != nil {
		vk.Close()
		return err
	}
	lc.ReadyCheck(func(ctx context.Context) error { return vk.Do(ctx, vk.B().Ping().Build()).Error() })
	lc.Go("admin", func(context.Context) error { return admin.Serve(adminLn) })
	lc.Go("consumer", cons.Run)

	lc.OnStop("stop consuming", cons.Stop)
	lc.OnStop("flush deliveries", batcher.Close)
	lc.OnStop("close clients", func(context.Context) error {
		err := gws.Close()
		vk.Close()
		return errors.Join(err)
	})
	lc.OnStop("admin", admin.Shutdown)
	lc.OnStop("flush telemetry", tel.Shutdown)

	slog.InfoContext(ctx, "push-router serving", "topic", adapters.TopicOutbound, "admin", adminAddr, "linger", linger.String())
	return lc.Run(ctx)
}
