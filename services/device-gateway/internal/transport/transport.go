// Package transport is the gateway's edge (gateway TSD §3.1): HTTP/3 over QUIC and HTTP/2
// over TLS on the same port, serving the same Connect handler.
package transport

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"

	"github.com/h2a26/go/gen/rh/device/v1/devicev1connect"
	"github.com/h2a26/go/services/device-gateway/internal/deviceapi"
)

// Options configure the listeners.
type Options struct {
	Addr string // host:port for both UDP (h3) and TCP (h2)
	TLS  *tls.Config
	// ServerID is AWS_LBC_QUIC_SERVER_ID: embedded in every connection ID so the NLB keeps a
	// migrating client on this pod. Empty locally.
	ServerID string
	// HandshakesPerSec above which new QUIC connections must prove their address with a
	// Retry first (TM-11); 0 means 200.
	HandshakesPerSec int
	// MaxConnsPerIP bounds TCP connections from one address (carrier-grade NAT shares
	// addresses); 0 means 2,000.
	MaxConnsPerIP int
}

// Servers are the running listeners.
type Servers struct {
	H3   *http3.Server
	H2   *http.Server
	Addr string
	udp  net.PacketConn
	tr   *quic.Transport
}

// QUIC settings (gateway TSD §3.1).
func quicConfig() *quic.Config {
	return &quic.Config{MaxIdleTimeout: 30 * time.Second, KeepAlivePeriod: 15 * time.Second, MaxIncomingStreams: 4,
		Allow0RTT: true}
}

// Listen starts both servers on o.Addr ("127.0.0.1:0" picks one free port for both).
func Listen(o Options, h http.Handler) (*Servers, error) {
	if o.HandshakesPerSec <= 0 {
		o.HandshakesPerSec = 200
	}
	if o.MaxConnsPerIP <= 0 {
		o.MaxConnsPerIP = 2000
	}
	var udp net.PacketConn
	var tcp net.Listener
	var err error
	for range 20 { // a port free on both UDP and TCP
		if udp, err = net.ListenPacket("udp", o.Addr); err != nil {
			return nil, err
		}
		if tcp, err = net.Listen("tcp", udp.LocalAddr().String()); err == nil {
			break
		}
		udp.Close()
	}
	if err != nil {
		return nil, err
	}
	_, port, _ := net.SplitHostPort(udp.LocalAddr().String())
	tr := &quic.Transport{Conn: udp, VerifySourceAddress: newRate(o.HandshakesPerSec).over}
	if o.ServerID != "" {
		g, err := NewCIDGenerator(o.ServerID)
		if err != nil {
			udp.Close()
			tcp.Close()
			return nil, err
		}
		tr.ConnectionIDGenerator = g
	}
	ln, err := tr.ListenEarly(http3.ConfigureTLSConfig(o.TLS.Clone()), quicConfig())
	if err != nil {
		udp.Close()
		tcp.Close()
		return nil, err
	}
	s := &Servers{Addr: udp.LocalAddr().String(), udp: udp, tr: tr}
	s.H3 = &http3.Server{Handler: Wrap(h, "h3", ""), QUICConfig: quicConfig()}
	h2tls := o.TLS.Clone()
	h2tls.NextProtos = []string{"h2"}
	s.H2 = &http.Server{Handler: Wrap(h, "h2", `h3=":`+port+`"; ma=86400`), TLSConfig: h2tls, ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout: 2 * time.Minute}
	go func() { _ = s.H3.ServeListener(ln) }()
	go func() { _ = s.H2.ServeTLS(limitPerIP(tcp, o.MaxConnsPerIP), "", "") }()
	return s, nil
}

// Shutdown sends GOAWAY on both protocols and waits for requests to finish within ctx, at
// most ShutdownWait, then closes what is left: a client that vanished without closing its
// QUIC connection would otherwise hold the shutdown until its idle timeout.
func (s *Servers) Shutdown(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, ShutdownWait)
	defer cancel()
	var wg sync.WaitGroup
	var e3, e2 error
	wg.Go(func() { e3 = s.H3.Shutdown(ctx) })
	wg.Go(func() { e2 = s.H2.Shutdown(ctx) })
	wg.Wait()
	if ctx.Err() != nil {
		return s.Close()
	}
	_ = s.tr.Close()
	return errors.Join(e3, e2)
}

// ShutdownWait bounds Shutdown; streams are drained before it, so only short requests remain.
const ShutdownWait = 5 * time.Second

// Close stops both servers at once.
func (s *Servers) Close() error {
	e1, e2 := s.H3.Close(), s.H2.Close()
	_ = s.tr.Close()
	return errors.Join(e1, e2)
}

var reportPath = devicev1connect.DeviceServiceReportLocationsProcedure

// Wrap tags requests with their protocol, advertises HTTP/3 on HTTP/2 responses, and
// refuses 0-RTT for everything except ReportLocations (replayable, idempotent by seq;
// gateway TSD §3.2) with 425 Too Early, which makes the client retry after the handshake.
func Wrap(h http.Handler, proto, altSvc string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if altSvc != "" {
			w.Header().Set("Alt-Svc", altSvc)
		}
		if r.TLS != nil && !r.TLS.HandshakeComplete && r.URL.Path != reportPath {
			http.Error(w, "too early", http.StatusTooEarly)
			return
		}
		h.ServeHTTP(w, r.WithContext(deviceapi.WithProto(r.Context(), proto)))
	})
}

// rate counts QUIC handshakes per second; over the limit, new connections get a Retry.
type rate struct {
	limit int64
	sec   atomic.Int64
	n     atomic.Int64
}

func newRate(limit int) *rate { return &rate{limit: int64(limit)} }

func (r *rate) over(net.Addr) bool {
	now := time.Now().Unix()
	if r.sec.Swap(now) != now {
		r.n.Store(0)
	}
	return r.n.Add(1) > r.limit
}

// limitPerIP refuses TCP connections beyond max from one address (TM-11).
func limitPerIP(ln net.Listener, max int) net.Listener {
	return &ipLimit{Listener: ln, max: max, n: map[string]int{}}
}

type ipLimit struct {
	net.Listener
	max int
	mu  sync.Mutex
	n   map[string]int
}

func (l *ipLimit) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		ip, _, _ := net.SplitHostPort(c.RemoteAddr().String())
		l.mu.Lock()
		if l.n[ip] >= l.max {
			l.mu.Unlock()
			c.Close()
			continue
		}
		l.n[ip]++
		l.mu.Unlock()
		return &countedConn{Conn: c, release: func() {
			l.mu.Lock()
			if l.n[ip]--; l.n[ip] <= 0 {
				delete(l.n, ip)
			}
			l.mu.Unlock()
		}}, nil
	}
}

type countedConn struct {
	net.Conn
	once    sync.Once
	release func()
}

func (c *countedConn) Close() error {
	c.once.Do(c.release)
	return c.Conn.Close()
}

// CIDGenerator makes connection IDs that start with the NLB's server ID, followed by random
// bytes, so the load balancer routes a migrated connection back to this pod (gateway TSD
// §3.1). The exact format the NLB expects is open question 1, to be confirmed by spike S-01.
type CIDGenerator struct{ prefix []byte }

// CIDLen is the connection-ID length: the server ID plus at least 8 random bytes.
const CIDLen = 16

// NewCIDGenerator takes the server ID as hex (AWS_LBC_QUIC_SERVER_ID).
func NewCIDGenerator(serverID string) (*CIDGenerator, error) {
	b, err := hex.DecodeString(strings.TrimPrefix(serverID, "0x"))
	if err != nil || len(b) == 0 || len(b) > CIDLen-8 {
		return nil, fmt.Errorf("transport: QUIC server ID must be 1..%d hex bytes", CIDLen-8)
	}
	return &CIDGenerator{prefix: b}, nil
}

// GenerateConnectionID implements quic.ConnectionIDGenerator.
func (g *CIDGenerator) GenerateConnectionID() (quic.ConnectionID, error) {
	b := make([]byte, CIDLen)
	copy(b, g.prefix)
	if _, err := rand.Read(b[len(g.prefix):]); err != nil {
		return quic.ConnectionID{}, err
	}
	return quic.ConnectionIDFromBytes(b), nil
}

// ConnectionIDLen implements quic.ConnectionIDGenerator.
func (g *CIDGenerator) ConnectionIDLen() int { return CIDLen }

// SelfSigned is a throwaway certificate for local runs (production certificates come from
// cert-manager); clients must skip verification or trust the returned PEM.
func SelfSigned(hosts ...string) (*tls.Config, []byte, error) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: "device-gateway local"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(30 * 24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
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
	pem := pemEncode(der)
	return &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: k}}, MinVersion: tls.VersionTLS13}, pem, nil
}
