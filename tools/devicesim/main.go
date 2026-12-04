// Command devicesim simulates driver and rider apps speaking the device protocol
// (rh.device.v1, Connect over HTTP/3 with HTTP/2 fallback) for spike S-01, and keeps
// running afterwards as the connection-storm tool of the test strategy.
//
//	devicesim keys    -out keys/                      test signing key + JWKS for the gateway
//	devicesim gateway -addr :8443 -jwks keys/jwks.json -offers 300
//	devicesim run     -target gw.example:443 -key keys/key.pem -drivers 3000 -riders 750 \
//	                  -proto auto -ramp 200 -duration 2h -local-ips 10.0.1.10,10.0.1.11 -out run.json
//	devicesim flood   -target gw.example:443 -rate 500 -duration 100s -local-ips 10.0.2.10
//
// Offer delivery latency compares the envelope's server_time_ms with the local clock, so
// load hosts and gateways must run chrony against the Amazon Time Sync Service.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/h2a26/go/tools/devicesim/fakegw"
	"github.com/h2a26/go/tools/devicesim/sim"
	"github.com/h2a26/go/tools/internal/geo"
	"github.com/h2a26/go/tools/internal/testjwt"
)

func main() {
	log.SetFlags(0)
	if len(os.Args) < 2 {
		usage()
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	var err error
	switch os.Args[1] {
	case "keys":
		err = cmdKeys(os.Args[2:])
	case "gateway":
		err = cmdGateway(ctx, os.Args[2:])
	case "run":
		err = cmdRun(ctx, os.Args[2:])
	case "flood":
		err = cmdFlood(ctx, os.Args[2:])
	default:
		usage()
	}
	if err != nil {
		log.Fatal("devicesim: ", err)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: devicesim keys|gateway|run|flood [flags]")
	os.Exit(2)
}

func cmdKeys(args []string) error {
	fs := flag.NewFlagSet("keys", flag.ExitOnError)
	out := fs.String("out", "keys", "output directory")
	kid := fs.String("kid", "spike-"+time.Now().Format("20060102"), "key id")
	_ = fs.Parse(args)
	if err := os.MkdirAll(*out, 0o700); err != nil {
		return err
	}
	k, err := testjwt.Generate(*kid)
	if err != nil {
		return err
	}
	if err := k.WritePEM(filepath.Join(*out, "key.pem")); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(testjwt.JWKS{Keys: []testjwt.JWK{k.Public()}}, "", "  ")
	if err := os.WriteFile(filepath.Join(*out, "jwks.json"), b, 0o644); err != nil {
		return err
	}
	log.Printf("wrote %s/key.pem and %s/jwks.json (issuer %s; test use only)", *out, *out, testjwt.Issuer)
	return nil
}

func readJWKS(path string) (*testjwt.Verifier, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var set testjwt.JWKS
	if err := json.Unmarshal(b, &set); err != nil {
		return nil, err
	}
	return testjwt.NewVerifier(set)
}

func cmdGateway(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("gateway", flag.ExitOnError)
	addr := fs.String("addr", "127.0.0.1:8443", "UDP and TCP listen address")
	jwks := fs.String("jwks", "keys/jwks.json", "JWKS to verify tokens")
	pod := fs.String("pod", "fake-0", "pod id returned in X-Gw-Pod")
	offers := fs.Float64("offers", 50, "OfferCreated per second across connected drivers")
	positions := fs.Float64("positions", 200, "DriverPosition per second across connected riders")
	interval := fs.Duration("interval", 4*time.Second, "next_interval_ms returned to drivers")
	drainSpread := fs.Duration("drain-spread", 60*time.Second, "on SIGHUP: drain, spreading reconnect hints over this")
	_ = fs.Parse(args)
	v, err := readJWKS(*jwks)
	if err != nil {
		return err
	}
	host, _, _ := net.SplitHostPort(*addr)
	tlsConf, _, err := fakegw.SelfSigned(host, "localhost")
	if err != nil {
		return err
	}
	gw := fakegw.New(fakegw.Config{PodID: *pod, Verifier: v, OffersPerSec: *offers, PositionPerSec: *positions, NextInterval: *interval})
	srv, err := fakegw.Listen(*addr, tlsConf, gw.Handler())
	if err != nil {
		return err
	}
	defer srv.Close()
	go gw.Run(ctx)
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	log.Printf("fake gateway %s on %s (h3+h2, self-signed: run devicesim with -insecure); SIGHUP drains", *pod, srv.Addr)
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-hup:
			log.Printf("draining over %v", *drainSpread)
			gw.Drain(*drainSpread)
			time.AfterFunc(time.Second, gw.Undrain)
		case <-t.C:
			s := &gw.Stats
			log.Printf("streams=%d points=%d offers=%d acks=%d unauth=%d", s.Streams.Load(), s.Points.Load(), s.OffersSent.Load(), s.Acks.Load(), s.Unauthenticated.Load())
		}
	}
}

func clientTLS(caFile string, insecure bool, serverName string) (*tls.Config, error) {
	c := &tls.Config{MinVersion: tls.VersionTLS13, ServerName: serverName}
	switch {
	case insecure:
		c.InsecureSkipVerify = true // test gateways with self-signed certificates only
	case caFile != "":
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return nil, err
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("no certificates in %s", caFile)
		}
		c.RootCAs = pool
	}
	return c, nil
}

func parseIPs(s string) ([]net.IP, error) {
	var out []net.IP
	for part := range strings.SplitSeq(s, ",") {
		if part = strings.TrimSpace(part); part == "" {
			continue
		}
		ip := net.ParseIP(part)
		if ip == nil {
			return nil, fmt.Errorf("bad IP %q", part)
		}
		out = append(out, ip)
	}
	return out, nil
}

func cmdRun(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	var c sim.Config
	fs.StringVar(&c.Target, "target", "127.0.0.1:8443", "gateway host:port")
	fs.StringVar(&c.Proto, "proto", "auto", "h3, h2 or auto")
	keyFile := fs.String("key", "keys/key.pem", "test signing key from `devicesim keys`")
	fs.IntVar(&c.Drivers, "drivers", 100, "simulated drivers")
	fs.IntVar(&c.Riders, "riders", 0, "simulated riders (subscribe only)")
	fs.IntVar(&c.FirstUser, "first-user", 0, "first user number; give each load host its own range")
	fs.Float64Var(&c.RampPerSec, "ramp", 200, "new devices per second")
	fs.DurationVar(&c.Duration, "duration", 5*time.Minute, "hold time after the ramp")
	fs.DurationVar(&c.PingInterval, "ping", 4*time.Second, "initial ping interval")
	fs.DurationVar(&c.KeepAlive, "keepalive", 15*time.Second, "QUIC keep-alive / HTTP/2 ping period")
	fs.DurationVar(&c.HandshakeTimeout, "handshake-timeout", 3*time.Second, "per attempt before falling back")
	fs.DurationVar(&c.MigrateEvery, "migrate-every", 0, "move each HTTP/3 connection to a new source address this often")
	ips := fs.String("local-ips", "", "comma-separated source IPs (secondary private IPs of this host)")
	lat := fs.Float64("lat", 3.1390, "centre latitude")
	lng := fs.Float64("lng", 101.6869, "centre longitude")
	fs.Float64Var(&c.SpreadM, "spread", 15000, "radius of start positions, metres")
	fs.Uint64Var(&c.Seed, "seed", 1, "random seed")
	ca := fs.String("ca", "", "PEM CA bundle for the gateway certificate")
	insecure := fs.Bool("insecure", false, "skip certificate checks (fake gateway only)")
	sni := fs.String("sni", "", "TLS server name (default: host of -target)")
	out := fs.String("out", "", "write the JSON report here")
	_ = fs.Parse(args)
	var err error
	if c.Key, err = testjwt.ReadPEM(*keyFile); err != nil {
		return err
	}
	if c.LocalIPs, err = parseIPs(*ips); err != nil {
		return err
	}
	if *sni == "" {
		*sni, _, _ = net.SplitHostPort(c.Target)
	}
	if c.TLS, err = clientTLS(*ca, *insecure, *sni); err != nil {
		return err
	}
	c.Centre = geo.Point{Lat: *lat, Lng: *lng}
	c.Progress = os.Stderr
	s, err := sim.New(c)
	if err != nil {
		return err
	}
	rep := s.Run(ctx)
	b, _ := json.MarshalIndent(rep, "", "  ")
	fmt.Println(string(b))
	if *out != "" {
		return os.WriteFile(*out, b, 0o644)
	}
	return nil
}

func cmdFlood(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("flood", flag.ExitOnError)
	target := fs.String("target", "127.0.0.1:8443", "gateway host:port")
	perSec := fs.Float64("rate", 200, "new unauthenticated connections per second")
	d := fs.Duration("duration", 30*time.Second, "how long to keep opening connections")
	hold := fs.Duration("hold", 30*time.Second, "how long to hold each connection if the server does not close it")
	ips := fs.String("local-ips", "", "comma-separated source IPs (few, to exercise per-IP caps)")
	insecure := fs.Bool("insecure", true, "skip certificate checks")
	_ = fs.Parse(args)
	ipl, err := parseIPs(*ips)
	if err != nil {
		return err
	}
	host, _, _ := net.SplitHostPort(*target)
	tlsConf, err := clientTLS("", *insecure, host)
	if err != nil {
		return err
	}
	res, err := flood(ctx, *target, ipl, *perSec, *d, *hold, tlsConf)
	if err != nil {
		return err
	}
	b, _ := json.MarshalIndent(res, "", "  ")
	fmt.Println(string(b))
	return nil
}
