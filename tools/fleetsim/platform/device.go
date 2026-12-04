package platform

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"

	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
	"github.com/h2a26/go/gen/rh/device/v1/devicev1connect"
	"github.com/h2a26/go/tools/fleetsim/engine"
	"github.com/h2a26/go/tools/internal/geo"
	"github.com/h2a26/go/tools/internal/testjwt"
)

// DeviceSource drives simulated drivers through the device protocol (S-01): one
// HTTP/2 connection per online driver holding Subscribe, acking must-see frames and
// sending pings with ReportLocations. It is both the event source and the ping sink,
// and suits small runs (a few thousand drivers); devicesim covers HTTP/3 and scale.
type DeviceSource struct {
	Target string // gateway host:port
	TLS    *tls.Config
	Key    *testjwt.Key

	ctx  context.Context
	emit func(engine.PlatformEvent)

	mu    sync.Mutex
	conns map[string]*devConn

	// Connected counts open streams; a gateway may hold the response headers until the
	// first frame, so a stream counts once Subscribe returns.
	Connected, Reconnects, SubscribeErrors, Frames, Acks, Points, PointsDropped atomic.Int64
}

var (
	_ Source          = (*DeviceSource)(nil)
	_ engine.Presence = (*DeviceSource)(nil)
	_ engine.Sink     = (*DeviceSource)(nil)
)

type devConn struct {
	id     string
	cancel context.CancelFunc
	client devicev1connect.DeviceServiceClient
	tr     *http.Transport
	pts    chan *devicev1.LocationPoint

	mu       sync.Mutex
	token    string
	tokenExp time.Time
}

// Start implements Source.
func (s *DeviceSource) Start(ctx context.Context, emit func(engine.PlatformEvent)) error {
	if s.Key == nil || s.Target == "" {
		return errors.New("device source: need a gateway target and a JWT key")
	}
	s.ctx, s.emit, s.conns = ctx, emit, map[string]*devConn{}
	go func() {
		<-ctx.Done()
		s.mu.Lock()
		defer s.mu.Unlock()
		for id, c := range s.conns {
			c.cancel()
			c.tr.CloseIdleConnections()
			delete(s.conns, id)
		}
	}()
	return nil
}

// Online implements engine.Presence: connect the driver's app.
func (s *DeviceSource) Online(driverID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conns == nil || s.ctx.Err() != nil || s.conns[driverID] != nil {
		return
	}
	ctx, cancel := context.WithCancel(s.ctx)
	tr := &http.Transport{TLSClientConfig: s.TLS.Clone(), ForceAttemptHTTP2: true, MaxConnsPerHost: 1,
		HTTP2: &http.HTTP2Config{SendPingTimeout: 15 * time.Second, PingTimeout: 5 * time.Second}}
	c := &devConn{id: driverID, cancel: cancel, tr: tr, pts: make(chan *devicev1.LocationPoint, 64),
		client: devicev1connect.NewDeviceServiceClient(&http.Client{Transport: tr}, "https://"+s.Target)}
	s.conns[driverID] = c
	go s.subscribe(ctx, c)
	go s.pinger(ctx, c)
}

// Offline implements engine.Presence: the app disconnects.
func (s *DeviceSource) Offline(driverID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c := s.conns[driverID]; c != nil {
		c.cancel()
		c.tr.CloseIdleConnections()
		delete(s.conns, driverID)
	}
}

// Ping implements engine.Sink.
func (s *DeviceSource) Ping(p engine.Ping) error {
	s.mu.Lock()
	c := s.conns[p.DriverID]
	s.mu.Unlock()
	if c == nil {
		return nil
	}
	pt := &devicev1.LocationPoint{Seq: p.Seq, LatE7: geo.E7(p.Pos.Lat), LngE7: geo.E7(p.Pos.Lng), AccuracyM: 8,
		HeadingDeg: uint32(p.Heading), SpeedDmps: uint32(p.SpeedMps * 10), RecordedAtMs: time.Now().UnixMilli()}
	select {
	case c.pts <- pt:
	default:
		s.PointsDropped.Add(1)
	}
	return nil
}

// Close implements engine.Sink; connections close when the source's context ends.
func (s *DeviceSource) Close() error { return nil }

func (s *DeviceSource) bearer(c *devConn) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if c.token == "" || now.Add(2*time.Minute).After(c.tokenExp) {
		ttl := 15 * time.Minute
		tok, err := s.Key.Mint(testjwt.Claims{Sub: c.id, Role: "driver", Sid: "s-" + c.id, DeviceID: "sim-" + c.id, City: "KUL",
			Jti: fmt.Sprintf("%s-%d", c.id, now.UnixNano()), Tv: 1}, ttl, now)
		if err == nil {
			c.token, c.tokenExp = tok, now.Add(ttl)
		}
	}
	return "Bearer " + c.token
}

func withAuth[T any](s *DeviceSource, c *devConn, m *T) *connect.Request[T] {
	r := connect.NewRequest(m)
	r.Header().Set("Authorization", s.bearer(c))
	return r
}

func (s *DeviceSource) subscribe(ctx context.Context, c *devConn) {
	r := rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), 7))
	var lastSeq uint64
	first := true
	for ctx.Err() == nil {
		if !first {
			s.Reconnects.Add(1)
		}
		first = false
		st, err := c.client.Subscribe(ctx, withAuth(s, c, &devicev1.SubscribeRequest{LastSeq: lastSeq}))
		wait := time.Second + time.Duration(r.Int64N(int64(time.Second)))
		if err != nil {
			s.SubscribeErrors.Add(1)
		}
		if err == nil {
			s.Connected.Add(1)
			for st.Receive() {
				env := st.Msg()
				s.Frames.Add(1)
				if env.GetSeq() > lastSeq {
					lastSeq = env.GetSeq()
				}
				if ev, ok := FromEnvelope(c.id, env); ok {
					s.emit(ev)
				}
				if env.GetRequiresAck() {
					go s.ack(ctx, c, env.GetMsgId())
				}
			}
			if ms, err := strconv.Atoi(st.ResponseTrailer().Get("Reconnect-After-Ms")); err == nil && ms > 0 {
				wait = time.Duration(ms) * time.Millisecond // drain hint (gateway TSD §3.8)
			}
			st.Close()
			s.Connected.Add(-1)
		}
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
	}
}

func (s *DeviceSource) ack(ctx context.Context, c *devConn, id string) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := c.client.Ack(ctx, withAuth(s, c, &devicev1.AckRequest{MsgIds: []string{id}})); err == nil {
		s.Acks.Add(1)
	}
}

// pinger sends whatever points are waiting in one ReportLocations call, keeping
// unacknowledged points for the next call.
func (s *DeviceSource) pinger(ctx context.Context, c *devConn) {
	var buf []*devicev1.LocationPoint
	for {
		select {
		case <-ctx.Done():
			return
		case pt := <-c.pts:
			buf = append(buf, pt)
		}
		for len(c.pts) > 0 && len(buf) < 600 {
			buf = append(buf, <-c.pts)
		}
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		resp, err := c.client.ReportLocations(cctx, withAuth(s, c, &devicev1.ReportLocationsRequest{Points: buf}))
		cancel()
		if err != nil {
			if len(buf) > 300 { // keep the newest while the connection is down
				buf = buf[len(buf)-300:]
			}
			continue
		}
		acked := resp.Msg.GetAckedUpToSeq()
		keep := buf[:0]
		for _, p := range buf {
			if p.GetSeq() > acked {
				keep = append(keep, p)
			} else {
				s.Points.Add(1)
			}
		}
		buf = keep
	}
}

func tlsTrusting(pool *x509.CertPool) *tls.Config {
	return &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
}
