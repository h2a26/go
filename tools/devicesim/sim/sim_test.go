package sim

import (
	"context"
	"crypto/tls"
	"testing"
	"time"

	"github.com/h2a26/go/tools/devicesim/fakegw"
	"github.com/h2a26/go/tools/internal/testjwt"
)

type env struct {
	gw  *fakegw.Gateway
	srv *fakegw.Servers
	key *testjwt.Key
	tls *tls.Config
}

func start(t *testing.T, offersPerSec float64) *env {
	t.Helper()
	key, err := testjwt.Generate("spike-test")
	if err != nil {
		t.Fatal(err)
	}
	ver, err := testjwt.NewVerifier(testjwt.JWKS{Keys: []testjwt.JWK{key.Public()}})
	if err != nil {
		t.Fatal(err)
	}
	gw := fakegw.New(fakegw.Config{PodID: "pod-a", Verifier: ver, OffersPerSec: offersPerSec, PositionPerSec: 20, NextInterval: 500 * time.Millisecond})
	srvTLS, pool, err := fakegw.SelfSigned("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	srv, err := fakegw.Listen("127.0.0.1:0", srvTLS, gw.Handler())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go gw.Run(ctx)
	t.Cleanup(func() { cancel(); srv.Close() })
	return &env{gw: gw, srv: srv, key: key, tls: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS13}}
}

func (e *env) cfg(proto string) Config {
	return Config{Target: e.srv.Addr, Proto: proto, TLS: e.tls, Key: e.key, Drivers: 20, Riders: 5,
		RampPerSec: 200, Duration: 2 * time.Second, PingInterval: 500 * time.Millisecond, Seed: 1}
}

func TestOffersPingsAndAcks(t *testing.T) {
	for _, proto := range []string{"h3", "h2", "auto"} {
		t.Run(proto, func(t *testing.T) {
			e := start(t, 50)
			s, err := New(e.cfg(proto))
			if err != nil {
				t.Fatal(err)
			}
			rep := s.Run(context.Background())
			c := rep.Counters
			if c["offers"] < 40 || c["points_acked"] < 20 || c["positions"] == 0 || c["fallbacks"] != 0 || c["streams_lost"] != 0 {
				t.Fatalf("%v", c)
			}
			if acks := e.gw.Stats.Acks.Load(); acks < c["offers"]-5 {
				t.Fatalf("gateway saw %d acks for %d offers", acks, c["offers"])
			}
			if rep.Latency["offer_delivery"].P99Ms > 500 {
				t.Fatalf("delivery %+v", rep.Latency["offer_delivery"])
			}
		})
	}
}

func TestAutoFallsBackWhenUDPIsBlocked(t *testing.T) {
	e := start(t, 0)
	e.srv.H3.Close() // QUIC unreachable, TCP still open
	cfg := e.cfg("auto")
	cfg.Drivers, cfg.Riders = 3, 0
	cfg.HandshakeTimeout = 500 * time.Millisecond
	s, _ := New(cfg)
	rep := s.Run(context.Background())
	if rep.Counters["fallbacks"] != 3 || rep.Counters["points_acked"] == 0 {
		t.Fatalf("%v", rep.Counters)
	}
}

func TestDrainReconnectsWithHintAndKeepsOffers(t *testing.T) {
	e := start(t, 0)
	cfg := e.cfg("h3")
	cfg.Drivers, cfg.Riders = 10, 0
	cfg.Duration = 3 * time.Second
	s, _ := New(cfg)
	done := make(chan Report)
	go func() { done <- s.Run(context.Background()) }()
	time.Sleep(time.Second)
	// While streams are draining, offers are pushed: they must arrive through replay or Sync.
	e.gw.Drain(300 * time.Millisecond)
	for i := range 10 {
		e.gw.Push("drv-"+pad(i), "OfferCreated", nil, 20*time.Second, true)
	}
	time.Sleep(100 * time.Millisecond)
	e.gw.Undrain()
	rep := <-done
	c := rep.Counters
	if c["drain_hints"] < 10 || c["offers"]+c["offers_from_sync"] < 10 {
		t.Fatalf("%v", c)
	}
	if rep.Latency["reconnect"].Count < 10 {
		t.Fatalf("reconnects %+v", rep.Latency["reconnect"])
	}
}

func TestMigrationKeepsConnection(t *testing.T) {
	e := start(t, 0)
	cfg := e.cfg("h3")
	cfg.Drivers, cfg.Riders = 5, 0
	cfg.Duration = 3 * time.Second
	cfg.MigrateEvery = 300 * time.Millisecond
	s, _ := New(cfg)
	rep := s.Run(context.Background())
	c := rep.Counters
	if c["migrations"] == 0 || c["migrations_kept"] != c["migrations"] || c["streams_lost"] != 0 {
		t.Fatalf("%v", c)
	}
}

func pad(i int) string { return "000000"[:6] + string(rune('0'+i)) }
