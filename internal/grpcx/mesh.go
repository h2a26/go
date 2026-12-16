package grpcx

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/config"
)

// Mesh modes (ADR-0017).
const (
	// ModeMTLS: the process terminates mTLS with its own certificate and enforces its
	// RPC policy. Locally, in CI and wherever no mesh runs.
	ModeMTLS = "mtls"
	// ModeMesh: plaintext to the Istio ztunnel; the waypoint enforces the policy
	// generated from the same tables (tools/meshpolicy).
	ModeMesh = "mesh"
	// ModeOff: plaintext, no checks. Only with ENV=local, for debugging.
	ModeOff = "off"
)

// TrustDomain and Namespace make SPIFFE IDs in Istio's format, so the policy tables
// need no translation for the mesh.
const (
	TrustDomain = "cluster.local"
	Namespace   = "rh"
	// Developer is the identity of a person's tools (buf curl, fleetsim) on a laptop;
	// accepted for every RPC only with ENV=local.
	Developer = "developer"
)

// SPIFFEID returns the SPIFFE ID of a service (or Developer).
func SPIFFEID(name string) string {
	ns := Namespace
	if name == Developer {
		ns = "dev"
	}
	return fmt.Sprintf("spiffe://%s/ns/%s/sa/%s", TrustDomain, ns, name)
}

// Mesh is the process's identity on the service mesh.
type Mesh struct {
	Service string
	Mode    string
	// AllowDeveloper accepts the Developer identity for every RPC (ENV=local only).
	AllowDeveloper bool
	cert           tls.Certificate
	roots          *x509.CertPool
}

// MeshFromEnv reads MESH_MODE (default mtls) and MESH_CERT_DIR (default data/certs:
// ca.crt, <service>.crt, <service>.key from `make certs`).
func MeshFromEnv(e *config.Env, service string) (*Mesh, error) {
	env := e.String("ENV", "local")
	m := &Mesh{Service: service, Mode: e.String("MESH_MODE", ModeMTLS), AllowDeveloper: env == "local"}
	dir := e.String("MESH_CERT_DIR", "data/certs")
	switch m.Mode {
	case ModeMesh:
		if env == "local" {
			return nil, errors.New("MESH_MODE=mesh needs the Istio mesh; use mtls locally")
		}
		return m, nil
	case ModeOff:
		if env != "local" {
			return nil, errors.New("MESH_MODE=off is refused outside ENV=local")
		}
		return m, nil
	case ModeMTLS:
	default:
		return nil, fmt.Errorf("MESH_MODE %q: want mtls, mesh or off", m.Mode)
	}
	return m, m.load(dir, service)
}

// NewMesh loads an mtls identity from dir (tools and tests).
func NewMesh(dir, service string, allowDeveloper bool) (*Mesh, error) {
	m := &Mesh{Service: service, Mode: ModeMTLS, AllowDeveloper: allowDeveloper}
	return m, m.load(dir, service)
}

func (m *Mesh) load(dir, name string) error {
	cert, err := tls.LoadX509KeyPair(filepath.Join(dir, name+".crt"), filepath.Join(dir, name+".key"))
	if err != nil {
		return fmt.Errorf("mesh certificate for %s (run `make certs`): %w", name, err)
	}
	ca, err := os.ReadFile(filepath.Join(dir, "ca.crt"))
	if err != nil {
		return fmt.Errorf("mesh CA (run `make certs`): %w", err)
	}
	m.roots = x509.NewCertPool()
	if !m.roots.AppendCertsFromPEM(ca) {
		return errors.New("mesh CA: no certificate in ca.crt")
	}
	m.cert = cert
	return nil
}

func (m *Mesh) mtls() bool { return m != nil && m.Mode == ModeMTLS }

func (m *Mesh) serverCreds() credentials.TransportCredentials {
	return credentials.NewTLS(&tls.Config{Certificates: []tls.Certificate{m.cert}, ClientCAs: m.roots,
		ClientAuth: tls.RequireAndVerifyClientCert, MinVersion: tls.VersionTLS13})
}

func (m *Mesh) clientCreds() credentials.TransportCredentials {
	return credentials.NewTLS(&tls.Config{Certificates: []tls.Certificate{m.cert}, RootCAs: m.roots, MinVersion: tls.VersionTLS13})
}

var processMesh atomic.Pointer[Mesh]

// UseMesh sets the process's mesh identity for every NewServer and Dial after it. A
// service's main calls it once; tests that never call it get plaintext without checks.
func UseMesh(m *Mesh) { processMesh.Store(m) }

// Rule says who may call one RPC (ADR-0017). Callers are service names. Staff are the
// staff roles that may make the call through ops-bff, which must forward the staff
// member's identity (x-staff-id, x-staff-roles); ops-bff is never a caller on its own.
type Rule struct {
	Callers []string
	Staff   []string
}

// Policy maps full RPC method names ("/rh.trip.v1.TripService/GetTrip") to their rule.
// A method that is not listed is denied.
type Policy map[string]Rule

// OpsBFF is the only caller whose staff metadata is trusted (TM-23).
const OpsBFF = "ops-bff"

// Reasons for refusals.
const (
	ReasonCallerNotAllowed = "CALLER_NOT_ALLOWED"
	ReasonStaffNotAllowed  = "STAFF_NOT_ALLOWED"
)

type callerKey struct{}

// Caller returns the calling service's name as the mesh proved it, or "" when the
// process does not terminate mTLS itself.
func Caller(ctx context.Context) string {
	c, _ := ctx.Value(callerKey{}).(string)
	return c
}

// peerName reads the service name from the client certificate's SPIFFE URI SAN.
func peerName(ctx context.Context) (string, bool) {
	p, ok := peer.FromContext(ctx)
	if !ok {
		return "", false
	}
	ti, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok || len(ti.State.PeerCertificates) == 0 {
		return "", false
	}
	for _, u := range ti.State.PeerCertificates[0].URIs {
		if name, ok := spiffeName(u); ok {
			return name, true
		}
	}
	return "", false
}

func spiffeName(u *url.URL) (string, bool) {
	if u.Scheme != "spiffe" || u.Host != TrustDomain {
		return "", false
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) != 4 || parts[0] != "ns" || parts[2] != "sa" {
		return "", false
	}
	if (parts[1] == "dev") != (parts[3] == Developer) || (parts[1] != "dev" && parts[1] != Namespace) {
		return "", false
	}
	return parts[3], true
}

// open methods: health checks.
func open(method string) bool { return strings.HasPrefix(method, "/grpc.health.v1.Health/") }

// authorize applies the policy to one call and returns ctx with the caller.
func authorize(ctx context.Context, m *Mesh, p Policy, method string) (context.Context, error) {
	if !m.mtls() {
		// The mesh admits only listed callers and lets only ops-bff send staff metadata
		// (tools/meshpolicy); the staff role is still the service's to check.
		if p != nil && staffRoles(ctx) != nil && !staffAllowed(ctx, p[method]) {
			return ctx, apperr.New(apperr.PermissionDenied, ReasonStaffNotAllowed, "no staff role allows this call")
		}
		return ctx, nil
	}
	caller, ok := peerName(ctx)
	if !ok {
		return ctx, apperr.New(apperr.Unauthenticated, ReasonCallerNotAllowed, "no service identity")
	}
	ctx = context.WithValue(ctx, callerKey{}, caller)
	if open(method) || (caller == Developer && m.AllowDeveloper) {
		return ctx, nil
	}
	if strings.HasPrefix(method, "/grpc.reflection.") {
		return ctx, apperr.New(apperr.PermissionDenied, ReasonCallerNotAllowed, "reflection is for developers")
	}
	r, listed := p[method]
	if caller == OpsBFF {
		if !listed || staffRoles(ctx) == nil || !staffAllowed(ctx, r) {
			return ctx, apperr.New(apperr.PermissionDenied, ReasonStaffNotAllowed, "no staff role allows this call")
		}
		return ctx, nil
	}
	if err := staffOnlyFromOpsBFF(ctx, caller); err != nil {
		return ctx, err
	}
	if !listed || !slices.Contains(r.Callers, caller) {
		return ctx, apperr.New(apperr.PermissionDenied, ReasonCallerNotAllowed, caller+" may not call "+method)
	}
	return ctx, nil
}

// staffAllowed says whether one of the forwarded staff roles is among the rule's.
func staffAllowed(ctx context.Context, r Rule) bool {
	return slices.ContainsFunc(staffRoles(ctx), func(s string) bool { return slices.Contains(r.Staff, s) })
}

// staffRoles returns the forwarded staff roles, or nil when the call carries no staff.
func staffRoles(ctx context.Context) []string {
	md, _ := metadata.FromIncomingContext(ctx)
	if len(md.Get("x-staff-id")) == 0 || md.Get("x-staff-id")[0] == "" {
		return nil
	}
	var out []string
	for _, v := range md.Get("x-staff-roles") {
		for r := range strings.SplitSeq(v, ",") {
			if r = strings.TrimSpace(r); r != "" {
				out = append(out, r)
			}
		}
	}
	if out == nil {
		out = []string{}
	}
	return out
}

// staffOnlyFromOpsBFF refuses staff metadata from anyone but ops-bff (TM-23).
func staffOnlyFromOpsBFF(ctx context.Context, caller string) error {
	if caller == OpsBFF {
		return nil
	}
	md, _ := metadata.FromIncomingContext(ctx)
	if len(md.Get("x-staff-id")) > 0 || len(md.Get("x-staff-roles")) > 0 {
		return apperr.New(apperr.PermissionDenied, ReasonStaffNotAllowed, "staff identity is accepted only from ops-bff")
	}
	return nil
}

func policyUnary(m *Mesh, p Policy) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
		ctx, err := authorize(ctx, m, p, info.FullMethod)
		if err != nil {
			return nil, err
		}
		return h(ctx, req)
	}
}

type wrappedStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (w wrappedStream) Context() context.Context { return w.ctx }

func policyStream(m *Mesh, p Policy) grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, h grpc.StreamHandler) error {
		ctx, err := authorize(ss.Context(), m, p, info.FullMethod)
		if err != nil {
			return err
		}
		return h(srv, wrappedStream{ss, ctx})
	}
}

// SetupMesh reads the process's mesh identity from the environment and uses it
// (MeshFromEnv, UseMesh). Every service's serve calls it first.
func SetupMesh(service string) error {
	m, err := MeshFromEnv(config.FromOS(), service)
	if err != nil {
		return err
	}
	UseMesh(m)
	return nil
}

// WithCaller returns ctx as if the mesh had proved caller (tests of code that reads
// Caller).
func WithCaller(ctx context.Context, caller string) context.Context {
	return context.WithValue(ctx, callerKey{}, caller)
}

// ClientIPHeader carries the app's address (from the trusted proxy hop) from the BFFs to
// the domain services that limit by it; trust it only from a BFF (hardening H7).
const ClientIPHeader = "x-client-ip"

// StaffRoles are the staff roles ops-bff forwarded (x-staff-roles), or nil; services use
// them for limits within an RPC the policy already allowed (a refund's amount).
func StaffRoles(ctx context.Context) []string { return staffRoles(ctx) }

// StaffID is the staff member ops-bff forwarded (x-staff-id), or "". Only ops-bff can
// send it (staffOnlyFromOpsBFF), and the policy has already checked the roles.
func StaffID(ctx context.Context) string {
	md, _ := metadata.FromIncomingContext(ctx)
	if v := md.Get("x-staff-id"); len(v) > 0 {
		return v[0]
	}
	return ""
}
