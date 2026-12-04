// Package sim runs many simulated driver and rider apps against a device gateway using
// the real device protocol (Connect over HTTP/3 or HTTP/2), for spike S-01.
package sim

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/h2a26/go/tools/internal/geo"
	"github.com/h2a26/go/tools/internal/testjwt"
)

// Config describes a run.
type Config struct {
	Target           string // host:port of the gateway (or its NLB)
	Proto            string // h3, h2 or auto (HTTP/3 with HTTP/2 fallback, as the apps do)
	TLS              *tls.Config
	Key              *testjwt.Key
	Drivers, Riders  int
	FirstUser        int           // user ids are drv-<n> / rdr-<n> from here, so hosts do not collide
	RampPerSec       float64       // new devices per second
	Duration         time.Duration // after the ramp
	PingInterval     time.Duration // until the server says otherwise
	KeepAlive        time.Duration // QUIC keep-alive and HTTP/2 ping period (gateway: 15 s)
	HandshakeTimeout time.Duration // per attempt before fallback (3 s)
	MigrateEvery     time.Duration // 0 = never; HTTP/3 only
	LocalIPs         []net.IP      // source addresses to spread devices over
	Centre           geo.Point
	SpreadM          float64
	Seed             uint64
	Progress         io.Writer
	ProgressEvery    time.Duration
}

func (c *Config) defaults() {
	if c.Proto == "" {
		c.Proto = "auto"
	}
	if c.PingInterval == 0 {
		c.PingInterval = 4 * time.Second
	}
	if c.KeepAlive == 0 {
		c.KeepAlive = 15 * time.Second
	}
	if c.HandshakeTimeout == 0 {
		c.HandshakeTimeout = 3 * time.Second
	}
	if c.RampPerSec == 0 {
		c.RampPerSec = 500
	}
	if c.Centre == (geo.Point{}) {
		c.Centre = geo.Point{Lat: 3.1390, Lng: 101.6869} // Kuala Lumpur
	}
	if c.SpreadM == 0 {
		c.SpreadM = 15000
	}
	if c.ProgressEvery == 0 {
		c.ProgressEvery = 10 * time.Second
	}
}

// Sim is one run.
type Sim struct {
	cfg Config
	st  *Stats
	ipN atomic.Int64
}

// New prepares a run.
func New(cfg Config) (*Sim, error) {
	cfg.defaults()
	if cfg.Key == nil || cfg.TLS == nil || cfg.Target == "" {
		return nil, fmt.Errorf("sim: Target, TLS and Key are required")
	}
	switch cfg.Proto {
	case "h3", "h2", "auto":
	default:
		return nil, fmt.Errorf("sim: proto must be h3, h2 or auto")
	}
	return &Sim{cfg: cfg, st: newStats()}, nil
}

// Stats exposes live counters.
func (s *Sim) Stats() *Stats { return s.st }

func (s *Sim) nextIP() net.IP {
	if len(s.cfg.LocalIPs) == 0 {
		return nil
	}
	return s.cfg.LocalIPs[int(s.ipN.Add(1)-1)%len(s.cfg.LocalIPs)]
}

// Run ramps devices up, holds for Duration, then stops them and returns the report.
func (s *Sim) Run(ctx context.Context) Report {
	c := s.cfg
	start := time.Now()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stopProgress := make(chan struct{})
	if c.Progress != nil {
		go func() {
			t := time.NewTicker(c.ProgressEvery)
			defer t.Stop()
			for {
				select {
				case <-stopProgress:
					return
				case <-t.C:
					s.st.Progress(c.Progress)
				}
			}
		}()
	}
	var wg sync.WaitGroup
	total := c.Drivers + c.Riders
	gap := time.Duration(float64(time.Second) / c.RampPerSec)
	r := rand.New(rand.NewPCG(c.Seed, 7))
	for i := range total {
		if sleep(ctx, time.Until(start.Add(time.Duration(i)*gap))) != nil {
			break
		}
		role, prefix, n := "driver", "drv", c.FirstUser+i
		if i >= c.Drivers {
			role, prefix, n = "rider", "rdr", c.FirstUser+i-c.Drivers
		}
		d := &device{
			s: s, n: c.FirstUser + i, userID: fmt.Sprintf("%s-%07d", prefix, n), role: role,
			r: rand.New(rand.NewPCG(c.Seed, uint64(c.FirstUser+i))), seed: c.Seed ^ uint64(c.FirstUser+i)<<20, ip: s.nextIP(),
			seen: map[string]time.Time{}, heading: r.Float64() * 360,
			pos: geo.Offset(c.Centre, r.Float64()*360, c.SpreadM*r.Float64()),
		}
		wg.Add(1)
		go func() { defer wg.Done(); d.run(ctx) }()
	}
	_ = sleep(ctx, c.Duration)
	cancel()
	wg.Wait()
	close(stopProgress)
	return Report{
		StartedAt: start.UTC(), Seconds: time.Since(start).Seconds(),
		Config: map[string]any{"target": c.Target, "proto": c.Proto, "drivers": c.Drivers, "riders": c.Riders,
			"ramp_per_s": c.RampPerSec, "migrate_every_s": c.MigrateEvery.Seconds(), "local_ips": len(c.LocalIPs)},
		Counters: s.st.counters(), Latency: s.st.latencies(),
	}
}
