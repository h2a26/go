// Package fakegw is a stand-in device gateway for exercising devicesim without the S-01
// prototype. It implements rh.device.v1.DeviceService over HTTP/3 and HTTP/2 on one port,
// verifies test JWTs, keeps a per-user inbox of must-see messages, emits offers to
// connected drivers and positions to riders at configured rates, and drains like the
// real gateway (gateway TSD §3.8). It is a test double, not the prototype: no Kafka,
// no Valkey, no connection-ID routing.
package fakegw

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"math/big"
	mrand "math/rand/v2"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"
	"github.com/quic-go/quic-go/http3"
	"google.golang.org/protobuf/proto"

	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
	"github.com/h2a26/go/gen/rh/device/v1/devicev1connect"
	"github.com/h2a26/go/tools/internal/testjwt"
)

// Config tunes the fake.
type Config struct {
	PodID          string
	Verifier       *testjwt.Verifier
	OffersPerSec   float64 // OfferCreated frames per second across all connected drivers
	PositionPerSec float64 // DriverPosition frames per second across all connected riders
	OfferTTL       time.Duration
	NextInterval   time.Duration // returned in ReportLocationsResponse
}

// Stats are counters the tests and the CLI read.
type Stats struct {
	Streams, Points, OffersSent, Acks, Unauthenticated atomic.Int64
}

type stream struct {
	epoch  uint64
	frames chan *devicev1.DeviceEnvelope
	drain  chan time.Duration // reconnect hint
	role   string
}

type user struct {
	seq     uint64
	inbox   map[string]*devicev1.DeviceEnvelope
	lastPt  uint64
	current *stream
}

// Gateway is the fake.
type Gateway struct {
	cfg   Config
	Stats Stats

	mu       sync.Mutex
	users    map[string]*user
	epoch    uint64
	msgN     uint64
	draining atomic.Bool
}

// New returns a gateway.
func New(cfg Config) *Gateway {
	if cfg.OfferTTL == 0 {
		cfg.OfferTTL = 20 * time.Second
	}
	if cfg.NextInterval == 0 {
		cfg.NextInterval = 4 * time.Second
	}
	if cfg.PodID == "" {
		cfg.PodID = "fake-0"
	}
	return &Gateway{cfg: cfg, users: map[string]*user{}}
}

var _ devicev1connect.DeviceServiceHandler = (*Gateway)(nil)

func (g *Gateway) auth(h http.Header) (*testjwt.Claims, error) {
	tok, ok := strings.CutPrefix(h.Get("Authorization"), "Bearer ")
	if !ok {
		g.Stats.Unauthenticated.Add(1)
		return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("missing bearer token"))
	}
	c, err := g.cfg.Verifier.Verify(tok)
	if err != nil {
		g.Stats.Unauthenticated.Add(1)
		return nil, connect.NewError(connect.CodeUnauthenticated, err)
	}
	return c, nil
}

func (g *Gateway) userLocked(id string) *user {
	u := g.users[id]
	if u == nil {
		u = &user{inbox: map[string]*devicev1.DeviceEnvelope{}}
		g.users[id] = u
	}
	return u
}

// ReportLocations acks points in order, dropping repeats (gateway TSD §3.4 step 2).
func (g *Gateway) ReportLocations(_ context.Context, req *connect.Request[devicev1.ReportLocationsRequest]) (*connect.Response[devicev1.ReportLocationsResponse], error) {
	c, err := g.auth(req.Header())
	if err != nil {
		return nil, err
	}
	if c.Role != "driver" {
		return nil, connect.NewError(connect.CodePermissionDenied, errors.New("drivers only"))
	}
	pts := req.Msg.GetPoints()
	if len(pts) == 0 || len(pts) > 600 {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("1..600 points"))
	}
	g.mu.Lock()
	u := g.userLocked(c.Sub)
	for _, p := range pts {
		if p.GetSeq() > u.lastPt {
			u.lastPt = p.GetSeq()
			g.Stats.Points.Add(1)
		}
	}
	acked := u.lastPt
	g.mu.Unlock()
	res := connect.NewResponse(&devicev1.ReportLocationsResponse{AckedUpToSeq: acked, NextIntervalMs: uint32(g.cfg.NextInterval.Milliseconds())})
	return res, nil
}

// Subscribe replays the inbox after last_seq, then streams live frames.
func (g *Gateway) Subscribe(ctx context.Context, req *connect.Request[devicev1.SubscribeRequest], out *connect.ServerStream[devicev1.DeviceEnvelope]) error {
	c, err := g.auth(req.Header())
	if err != nil {
		return err
	}
	if g.draining.Load() {
		return drainErr(time.Duration(mrand.Int64N(int64(5 * time.Second))))
	}
	st := &stream{frames: make(chan *devicev1.DeviceEnvelope, 64), drain: make(chan time.Duration, 1), role: c.Role}
	now := time.Now().UnixMilli()
	g.mu.Lock()
	u := g.userLocked(c.Sub)
	if u.current != nil {
		close(u.current.drain) // one active stream per user: the older one closes
	}
	g.epoch++
	st.epoch = g.epoch
	u.current = st
	var replay []*devicev1.DeviceEnvelope
	for _, e := range u.inbox {
		if e.GetSeq() > req.Msg.GetLastSeq() && e.GetExpiresAtMs() > now {
			replay = append(replay, e)
		}
	}
	g.mu.Unlock()
	g.Stats.Streams.Add(1)
	defer func() {
		g.mu.Lock()
		if u.current == st {
			u.current = nil
		}
		g.mu.Unlock()
	}()
	for _, e := range sortBySeq(replay) {
		if err := out.Send(e); err != nil {
			return err
		}
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case hint, ok := <-st.drain:
			if !ok {
				return connect.NewError(connect.CodeAborted, errors.New("replaced by a newer stream"))
			}
			return drainErr(hint)
		case e := <-st.frames:
			if err := out.Send(e); err != nil {
				return err
			}
		}
	}
}

func drainErr(hint time.Duration) error {
	e := connect.NewError(connect.CodeUnavailable, errors.New("gateway draining"))
	e.Meta().Set("Reconnect-After-Ms", strconv.FormatInt(hint.Milliseconds(), 10))
	return e
}

func sortBySeq(es []*devicev1.DeviceEnvelope) []*devicev1.DeviceEnvelope {
	for i := 1; i < len(es); i++ {
		for j := i; j > 0 && es[j].GetSeq() < es[j-1].GetSeq(); j-- {
			es[j], es[j-1] = es[j-1], es[j]
		}
	}
	return es
}

// Sync returns server time and the newest unexpired offer.
func (g *Gateway) Sync(_ context.Context, req *connect.Request[devicev1.SyncRequest]) (*connect.Response[devicev1.SyncResponse], error) {
	c, err := g.auth(req.Header())
	if err != nil {
		return nil, err
	}
	now := time.Now().UnixMilli()
	res := &devicev1.SyncResponse{ServerTimeMs: now}
	g.mu.Lock()
	var newest *devicev1.DeviceEnvelope
	for _, e := range g.userLocked(c.Sub).inbox {
		if e.GetType() == "OfferCreated" && e.GetExpiresAtMs() > now && (newest == nil || e.GetSeq() > newest.GetSeq()) {
			newest = e
		}
	}
	g.mu.Unlock()
	if newest != nil {
		var o devicev1.OfferCreated
		if proto.Unmarshal(newest.GetPayload(), &o) == nil {
			res.ActiveOffer = &devicev1.ActiveOffer{Offer: &o, RemainingMs: newest.GetExpiresAtMs() - now}
		}
	}
	if c.Role == "driver" {
		res.DriverState = &devicev1.DriverState{State: "AVAILABLE"}
	}
	return connect.NewResponse(res), nil
}

// Ack removes messages from the inbox.
func (g *Gateway) Ack(_ context.Context, req *connect.Request[devicev1.AckRequest]) (*connect.Response[devicev1.AckResponse], error) {
	c, err := g.auth(req.Header())
	if err != nil {
		return nil, err
	}
	g.mu.Lock()
	u := g.userLocked(c.Sub)
	for _, id := range req.Msg.GetMsgIds() {
		if _, ok := u.inbox[id]; ok {
			delete(u.inbox, id)
			g.Stats.Acks.Add(1)
		}
	}
	g.mu.Unlock()
	return connect.NewResponse(&devicev1.AckResponse{}), nil
}

// Push sends one envelope of the given type to a user, as push-router's Deliver would.
// Must-see types go to the inbox first so replay and Sync can find them.
func (g *Gateway) Push(userID, typ string, payload []byte, ttl time.Duration, mustSee bool) {
	now := time.Now()
	g.mu.Lock()
	u := g.userLocked(userID)
	u.seq++
	g.msgN++
	e := &devicev1.DeviceEnvelope{MsgId: fmt.Sprintf("m%d", g.msgN), Seq: u.seq, Type: typ, ServerTimeMs: now.UnixMilli(),
		ExpiresAtMs: now.Add(ttl).UnixMilli(), RequiresAck: mustSee, Payload: payload}
	if mustSee {
		u.inbox[e.MsgId] = e
	}
	st := u.current
	g.mu.Unlock()
	if st != nil {
		select {
		case st.frames <- e:
		default: // slow client: the inbox and Sync are the safety net
		}
	}
}

// Run emits offers and positions until ctx ends.
func (g *Gateway) Run(ctx context.Context) {
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	var offerDebt, posDebt float64
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		offerDebt += g.cfg.OffersPerSec / 100
		posDebt += g.cfg.PositionPerSec / 100
		if offerDebt < 1 && posDebt < 1 {
			continue
		}
		var drivers, riders []string
		g.mu.Lock()
		for id, u := range g.users {
			if u.current == nil {
				continue
			}
			if u.current.role == "driver" {
				drivers = append(drivers, id)
			} else {
				riders = append(riders, id)
			}
		}
		g.mu.Unlock()
		for ; offerDebt >= 1; offerDebt-- {
			if len(drivers) == 0 {
				offerDebt = 0
				break
			}
			now := time.Now()
			o := &devicev1.OfferCreated{OfferId: fmt.Sprintf("o%d", now.UnixNano()), TripId: "t", PickupEtaS: 240,
				EstEarningsSen: 1200, HardCapAtMs: now.Add(g.cfg.OfferTTL).UnixMilli()}
			b, _ := proto.Marshal(o)
			g.Push(drivers[mrand.IntN(len(drivers))], "OfferCreated", b, g.cfg.OfferTTL, true)
			g.Stats.OffersSent.Add(1)
		}
		for ; posDebt >= 1; posDebt-- {
			if len(riders) == 0 {
				posDebt = 0
				break
			}
			g.Push(riders[mrand.IntN(len(riders))], "DriverPosition", nil, 10*time.Second, false)
		}
	}
}

// Drain closes every stream with a reconnect hint spread uniformly over [0, spread),
// and refuses new streams until Undrain.
func (g *Gateway) Drain(spread time.Duration) {
	g.draining.Store(true)
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, u := range g.users {
		if u.current != nil {
			var hint time.Duration
			if spread > 0 {
				hint = time.Duration(mrand.Int64N(int64(spread)))
			}
			select {
			case u.current.drain <- hint:
			default:
			}
		}
	}
}

// Undrain accepts streams again (the "new pod" after a rolling restart).
func (g *Gateway) Undrain() { g.draining.Store(false) }

// Handler returns the Connect handler with the pod header the simulator uses to see
// which pod served a request.
func (g *Gateway) Handler() http.Handler {
	path, h := devicev1connect.NewDeviceServiceHandler(g)
	mux := http.NewServeMux()
	mux.Handle(path, h)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Gw-Pod", g.cfg.PodID)
		mux.ServeHTTP(w, r)
	})
}

// Servers listens for HTTP/3 on UDP and HTTP/2 on TCP at the same address.
type Servers struct {
	H3   *http3.Server
	H2   *http.Server
	Addr string
	udp  net.PacketConn
	tcp  net.Listener
}

// Listen starts both servers. addr "127.0.0.1:0" picks a free port for both.
func Listen(addr string, tlsConf *tls.Config, h http.Handler) (*Servers, error) {
	var udp net.PacketConn
	var tcp net.Listener
	var err error
	for range 20 { // find a port free on both UDP and TCP
		udp, err = net.ListenPacket("udp", addr)
		if err != nil {
			return nil, err
		}
		tcp, err = net.Listen("tcp", udp.LocalAddr().String())
		if err == nil {
			break
		}
		udp.Close()
	}
	if err != nil {
		return nil, err
	}
	s := &Servers{Addr: udp.LocalAddr().String(), udp: udp, tcp: tcp}
	s.H3 = &http3.Server{Handler: h, TLSConfig: http3.ConfigureTLSConfig(tlsConf.Clone())}
	h2tls := tlsConf.Clone()
	h2tls.NextProtos = []string{"h2"}
	s.H2 = &http.Server{Handler: h, TLSConfig: h2tls, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = s.H3.Serve(udp) }()
	go func() { _ = s.H2.ServeTLS(tcp, "", "") }()
	return s, nil
}

// Close stops both servers.
func (s *Servers) Close() error {
	e1 := s.H3.Close()
	e2 := s.H2.Close()
	s.udp.Close()
	return errors.Join(e1, e2)
}

// SelfSigned returns a TLS config with a throwaway certificate for the given hosts, and
// a pool that trusts it.
func SelfSigned(hosts ...string) (*tls.Config, *x509.CertPool, error) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: "devicesim fake gateway"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(30 * 24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	for _, h := range hosts {
		if ip := net.ParseIP(h); ip != nil {
			tpl.IPAddresses = append(tpl.IPAddresses, ip)
		} else {
			tpl.DNSNames = append(tpl.DNSNames, h)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		return nil, nil, err
	}
	cert, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: k}}, MinVersion: tls.VersionTLS13}, pool, nil
}
