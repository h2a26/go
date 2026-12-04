package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/h2a26/go/tools/fleetsim/engine"
	"github.com/h2a26/go/tools/fleetsim/platform"
	"github.com/h2a26/go/tools/internal/testjwt"
)

// extFlags configure external mode (S-04: the simulator drives the platform prototypes).
type extFlags struct {
	mode, url, pricingURL, tripURL, dispatchURL, supplyURL string
	events, outboundTopic                                  string
	gateway, jwtKey, caFile                                string
	insecure                                               bool
	speed                                                  float64
	workers                                                int
}

func (x *extFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&x.mode, "platform", "none", "none (built-in dispatcher), fake (in-process stand-in, for dry runs) or grpc (the prototypes)")
	fs.StringVar(&x.url, "platform-url", "http://localhost:8080", "base URL for pricing, trip, dispatch and driver-supply (http:// is h2c)")
	fs.StringVar(&x.pricingURL, "pricing-url", "", "pricing URL (default -platform-url)")
	fs.StringVar(&x.tripURL, "trip-url", "", "trip URL (default -platform-url)")
	fs.StringVar(&x.dispatchURL, "dispatch-url", "", "dispatch URL (default -platform-url)")
	fs.StringVar(&x.supplyURL, "driver-supply-url", "", "driver-supply URL for GoOnline/GoOffline (default -platform-url)")
	fs.StringVar(&x.events, "events", "kafka", "grpc mode: where offers come from: kafka (device.outbound.v1 shortcut) or device (gateway, one stream per driver)")
	fs.StringVar(&x.outboundTopic, "outbound-topic", "device.outbound.v1", "events=kafka: topic")
	fs.StringVar(&x.gateway, "gateway", "", "events=device: gateway host:port")
	fs.StringVar(&x.jwtKey, "jwt-key", "", "events=device: test signing key (devicesim keys)")
	fs.StringVar(&x.caFile, "ca", "", "PEM roots for the gateway and https:// services")
	fs.BoolVar(&x.insecure, "insecure", false, "skip TLS verification (self-signed spike endpoints)")
	fs.Float64Var(&x.speed, "speed", 1, "platform=fake: simulated seconds per wall second")
	fs.IntVar(&x.workers, "workers", 128, "concurrent platform calls")
}

func (x *extFlags) tls() (*tls.Config, error) {
	c := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: x.insecure}
	if x.caFile != "" {
		b, err := os.ReadFile(x.caFile)
		if err != nil {
			return nil, err
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(b) {
			return nil, fmt.Errorf("%s: no certificates", x.caFile)
		}
		c.RootCAs = pool
	}
	return c, nil
}

func or(s, def string) string {
	if s != "" {
		return s
	}
	return def
}

// setup connects the engine to a platform. It returns the platform (for its call
// report) or nil in built-in mode.
func (x *extFlags) setup(ctx context.Context, e *engine.Engine, kafka engine.KafkaOptions) (*platform.Platform, error) {
	if x.mode == "none" {
		return nil, nil
	}
	tlsConf, err := x.tls()
	if err != nil {
		return nil, err
	}
	cfg := platform.Config{PricingURL: or(x.pricingURL, x.url), TripURL: or(x.tripURL, x.url), DispatchURL: or(x.dispatchURL, x.url),
		DriverSupplyURL: or(x.supplyURL, x.url), TLS: tlsConf, Workers: x.workers}
	var src platform.Source
	switch x.mode {
	case "fake":
		fake := &platform.Fake{OfferTTL: time.Duration(float64(15*time.Second) / x.speed)}
		ch := platform.NewChanSource()
		fake.Out = ch.Publish
		url, err := fake.Serve(ctx, "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		go fake.Run(ctx)
		cfg.PricingURL, cfg.TripURL, cfg.DispatchURL, cfg.DriverSupplyURL = url, url, url, url
		src = ch
		e.Sink = engine.Tee(e.Sink, fake)
		e.Speed = x.speed
		log.Printf("platform: in-process fake at %s (dry run; numbers say nothing about the prototypes)", url)
	case "grpc":
		if x.speed != 1 {
			return nil, fmt.Errorf("-speed is only for -platform fake")
		}
		switch x.events {
		case "kafka":
			kafka.Topic = x.outboundTopic
			src = &platform.KafkaSource{Opts: kafka}
		case "device":
			if x.gateway == "" || x.jwtKey == "" {
				return nil, fmt.Errorf("-events device needs -gateway and -jwt-key")
			}
			key, err := testjwt.ReadPEM(x.jwtKey)
			if err != nil {
				return nil, err
			}
			ds := &platform.DeviceSource{Target: x.gateway, TLS: tlsConf, Key: key}
			src = ds
			// Pings go through the gateway like a real app's; a -sink still gets a copy.
			e.Sink = engine.Tee(e.Sink, ds)
		default:
			return nil, fmt.Errorf("unknown -events %q", x.events)
		}
	default:
		return nil, fmt.Errorf("unknown -platform %q", x.mode)
	}
	p := platform.New(cfg, src)
	if err := p.Connect(ctx); err != nil {
		return nil, err
	}
	e.UsePlatform(p)
	return p, nil
}

func kafkaOpts(brokers, topic string, useTLS, useIAM bool) engine.KafkaOptions {
	return engine.KafkaOptions{Brokers: strings.Split(brokers, ","), Topic: topic, TLS: useTLS, IAM: useIAM}
}
