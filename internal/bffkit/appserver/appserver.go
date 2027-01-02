// Package appserver is the process wiring the BFFs share: configuration, Valkey, gRPC
// connections to domain services, the kit, the HTTP server and the lifecycle.
package appserver

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/valkey-io/valkey-go"
	"google.golang.org/grpc"

	"github.com/h2a26/go/internal/authn"
	"github.com/h2a26/go/internal/bffkit"
	"github.com/h2a26/go/internal/config"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/internal/run"
	"github.com/h2a26/go/internal/valkeyx"
)

// defaultAddrs are the domain services' local gRPC ports (README, ports table).
var defaultAddrs = map[string]string{
	"TRIP": "localhost:9100", "IDENTITY": "localhost:9200", "SUPPLY": "localhost:9300",
	"LOCATION": "localhost:9400", "PRICING": "localhost:9500", "DISPATCH": "localhost:9600",
	"LEDGER": "localhost:9900", "PAYMENTS": "localhost:9910", "MAPS": "localhost:9920",
	"SAFETY": "localhost:9930",
}

// Options describe one BFF.
type Options struct {
	Service, Prefix string // rider-bff, RIDER_BFF
	Addr, AdminAddr string // defaults
	Role            string // the app role for token auth; ignored with Auth
	Spec            *openapi3.T
	Routes          bffkit.Routes
	Classes         map[string]bffkit.Class // default bffkit.AppClasses()
	// Deps are the domain services called: <PREFIX>_<DEP>_ADDR, e.g. RIDER_BFF_TRIP_ADDR.
	Deps []string
	// Auth replaces bearer-token auth (ops-bff's staff sessions).
	Auth func(e *config.Env, vk valkey.Client) (bffkit.Authenticator, error)
	// NoVersionGate turns the app version gate off (the ops console is a web app).
	NoVersionGate bool
}

// Server is a loaded BFF, ready to Run.
type Server struct {
	Env    *config.Env
	Kit    *bffkit.Kit
	Valkey valkey.Client
	Conns  map[string]*grpc.ClientConn
	Life   *run.Lifecycle
	// Attestor verifies the apps' platform attestation (<PREFIX>_DEV_ATTESTATION picks the
	// local stand-in).
	Attestor bffkit.Attestor

	opts      Options
	closers   []closer
	addr      string
	adminAddr string
}

// Load reads the configuration and connects to Valkey and the domain services.
func Load(ctx context.Context, o Options) (*Server, error) {
	e := config.FromOS()
	if e.String("ENV", "local") != "local" {
		// The phone's check (Play Integrity, App Attest) is a stand-in (bffs TSD §12).
		return nil, errors.New(o.Service + ": only ENV=local is supported")
	}
	p := o.Prefix + "_"
	s := &Server{Env: e, opts: o, Conns: map[string]*grpc.ClientConn{}, Life: run.New(0)}
	s.addr = e.String(p+"ADDR", o.Addr)
	s.adminAddr = e.String(p+"ADMIN_ADDR", o.AdminAddr)
	deadline := e.Duration(p+"DEADLINE", 2*time.Second)
	issuer := e.String(p+"TOKEN_ISSUER", "http://localhost:9202")
	jwks := e.String(p+"JWKS_URL", issuer+"/.well-known/jwks.json")
	minVersions, upgrade := map[string]string{}, map[string]string{}
	if !o.NoVersionGate {
		for _, pl := range []string{"ios", "android"} {
			minVersions[pl] = e.String(p+"MIN_VERSION_"+strings.ToUpper(pl), "1.0.0")
			upgrade[pl] = e.String(p+"UPGRADE_URL_"+strings.ToUpper(pl), "")
		}
	}
	var proxies []*net.IPNet
	for _, c := range e.List(p+"TRUSTED_PROXIES", nil) {
		_, n, err := net.ParseCIDR(c)
		if err != nil {
			return nil, errors.New(p + "TRUSTED_PROXIES: " + err.Error())
		}
		proxies = append(proxies, n)
	}
	s.Attestor = bffkit.NoAttestor{}
	if e.Bool(p+"DEV_ATTESTATION", false) {
		s.Attestor = bffkit.DevAttestor{}
	}
	targets := map[string]string{}
	for _, d := range o.Deps {
		targets[d] = e.String(p+d+"_ADDR", defaultAddrs[d])
	}
	vcfg := valkeyx.ConfigFromEnv(e)
	if err := e.Err(); err != nil {
		return nil, err
	}
	vk, err := valkeyx.Open(ctx, vcfg)
	if err != nil {
		return nil, err
	}
	s.Valkey = vk
	for d, t := range targets {
		cc, err := bffkit.Dial(t)
		if err != nil {
			s.close()
			return nil, err
		}
		s.Conns[d] = cc
	}
	var auth bffkit.Authenticator = bffkit.TokenAuth{Role: o.Role,
		Verifier: &authn.Verifier{Issuer: issuer, Keys: &authn.KeySet{URL: jwks}, Deny: authn.ValkeyDeny{Client: vk}}}
	if o.Auth != nil {
		if auth, err = o.Auth(e, vk); err != nil {
			s.close()
			return nil, err
		}
	}
	classes := o.Classes
	if classes == nil {
		classes = bffkit.AppClasses()
	}
	s.Kit = bffkit.New(bffkit.Config{Name: o.Service, Spec: o.Spec, Routes: o.Routes, Auth: auth, Valkey: vk,
		MinVersions: minVersions, UpgradeURL: upgrade, Classes: classes, Deadline: deadline, TrustedProxies: proxies})
	return s, nil
}

func (s *Server) close() {
	for _, c := range s.Conns {
		_ = c.Close()
	}
	s.Valkey.Close()
}

// OnClose adds a shutdown step that runs after in-flight requests finished and before the
// connections close (ops-bff's audit producer flush).
func (s *Server) OnClose(name string, fn func(context.Context) error) {
	s.closers = append(s.closers, closer{name, fn})
}

type closer struct {
	name string
	fn   func(context.Context) error
}

// Run serves h until SIGTERM, then drains: stop accepting, finish in-flight requests, run
// the OnClose steps, close the connections, flush telemetry.
func (s *Server) Run(ctx context.Context, tel *obs.Telemetry, h http.Handler) error {
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 30 * time.Second, IdleTimeout: 90 * time.Second}
	ln, err := net.Listen("tcp", s.addr)
	if err != nil {
		s.close()
		return err
	}
	lc := s.Life
	admin, adminLn, err := lc.AdminServer(s.adminAddr)
	if err != nil {
		s.close()
		return err
	}
	lc.Go("http", func(context.Context) error { return srv.Serve(ln) })
	lc.Go("admin", func(context.Context) error { return admin.Serve(adminLn) })
	lc.OnStop("drain http", srv.Shutdown)
	for _, c := range s.closers {
		lc.OnStop(c.name, c.fn)
	}
	lc.OnStop("close clients", func(context.Context) error { s.close(); return nil })
	lc.OnStop("admin", admin.Shutdown)
	lc.OnStop("flush telemetry", tel.Shutdown)
	if _, dev := s.Attestor.(bffkit.DevAttestor); dev {
		slog.WarnContext(ctx, "device attestation is the local stand-in; never run this outside a laptop")
	}
	slog.InfoContext(ctx, s.opts.Service+" serving", "addr", s.addr, "admin", s.adminAddr)
	return lc.Run(ctx)
}
