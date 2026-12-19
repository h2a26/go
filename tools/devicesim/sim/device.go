package sim

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"
	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
	"google.golang.org/protobuf/proto"

	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
	"github.com/h2a26/go/gen/rh/device/v1/devicev1connect"
	"github.com/h2a26/go/internal/geo"
	"github.com/h2a26/go/tools/internal/testjwt"
)

// device is one simulated phone.
type device struct {
	s      *Sim
	n      int
	userID string
	role   string
	r      *rand.Rand // used only by run(); pinger and migrator have their own
	seed   uint64
	ip     net.IP

	mu        sync.Mutex
	proto     string // h3 or h2, current
	h2Until   time.Time
	client    devicev1connect.DeviceServiceClient
	closeTr   func()
	token     string
	tokenExp  time.Time
	lastPod   string
	connected bool

	// HTTP/3 state for migration.
	qconn    atomic.Pointer[quic.Conn]
	dials    atomic.Int64
	altTr    []*quic.Transport
	altPaths map[*quic.Conn][]*quic.Path
	altNext  int

	lastSeq uint64
	seen    map[string]time.Time

	// Location state (drivers).
	pos     geo.Point
	heading float64
	ptSeq   uint64
	buf     []*devicev1.LocationPoint
}

func (d *device) bearer() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := time.Now()
	if d.token == "" || now.Add(2*time.Minute).After(d.tokenExp) {
		ttl := 15 * time.Minute
		tok, err := d.s.cfg.Key.Mint(testjwt.Claims{Sub: d.userID, Role: d.role, Sid: "s-" + d.userID,
			DeviceID: fmt.Sprintf("dev-%d", d.n), City: "KUL", Jti: fmt.Sprintf("%s-%d", d.userID, now.UnixNano()), Tv: 1}, ttl, now)
		if err == nil {
			d.token, d.tokenExp = tok, now.Add(ttl)
		}
	}
	return "Bearer " + d.token
}

func req[T any](d *device, m *T) *connect.Request[T] {
	r := connect.NewRequest(m)
	r.Header().Set("Authorization", d.bearer())
	return r
}

func (d *device) setPod(h http.Header) (changed bool) {
	pod := h.Get("X-Gw-Pod")
	d.mu.Lock()
	defer d.mu.Unlock()
	changed = d.lastPod != "" && pod != "" && pod != d.lastPod
	if pod != "" {
		d.lastPod = pod
	}
	return changed
}

// build replaces the transport with one for proto.
func (d *device) build(protoName string) {
	cfg := d.s.cfg
	d.mu.Lock()
	if d.closeTr != nil {
		d.closeTr()
	}
	d.proto = protoName
	var rt http.RoundTripper
	switch protoName {
	case "h3":
		udp, err := net.ListenUDP("udp", &net.UDPAddr{IP: d.ip})
		if err != nil {
			udp, _ = net.ListenUDP("udp", nil)
		}
		qtr := &quic.Transport{Conn: udp}
		h3 := &http3.Transport{
			TLSClientConfig: cfg.TLS.Clone(),
			QUICConfig: &quic.Config{KeepAlivePeriod: cfg.KeepAlive, MaxIdleTimeout: 30 * time.Second,
				HandshakeIdleTimeout: cfg.HandshakeTimeout},
			Dial: func(ctx context.Context, addr string, tlsCfg *tls.Config, qcfg *quic.Config) (*quic.Conn, error) {
				ua, err := net.ResolveUDPAddr("udp", addr)
				if err != nil {
					return nil, err
				}
				c, err := qtr.Dial(ctx, ua, tlsCfg, qcfg)
				if err == nil {
					d.qconn.Store(c)
					d.dials.Add(1)
				}
				return c, err
			},
		}
		rt = h3
		alts := d.altTr
		d.altTr, d.altPaths = nil, nil
		d.closeTr = func() {
			h3.Close()
			for _, t := range alts {
				t.Close()
			}
			qtr.Close()
			udp.Close()
		}
	default:
		h2 := &http.Transport{
			TLSClientConfig:     cfg.TLS.Clone(),
			ForceAttemptHTTP2:   true,
			MaxConnsPerHost:     1,
			TLSHandshakeTimeout: cfg.HandshakeTimeout,
			IdleConnTimeout:     90 * time.Second,
			DialContext:         (&net.Dialer{LocalAddr: &net.TCPAddr{IP: d.ip}, Timeout: cfg.HandshakeTimeout}).DialContext,
			HTTP2:               &http.HTTP2Config{SendPingTimeout: cfg.KeepAlive, PingTimeout: 5 * time.Second},
		}
		rt = h2
		d.closeTr = h2.CloseIdleConnections
	}
	d.client = devicev1connect.NewDeviceServiceClient(&http.Client{Transport: rt}, "https://"+cfg.Target)
	d.mu.Unlock()
}

func (d *device) cl() devicev1connect.DeviceServiceClient {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.client
}

func (d *device) curProto() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.proto
}

// sync calls Sync with a deadline; it also (re)establishes the connection.
func (d *device) sync(ctx context.Context, timeout time.Duration) error {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	t0 := time.Now()
	res, err := d.cl().Sync(cctx, req(d, &devicev1.SyncRequest{}))
	if err != nil {
		if connect.CodeOf(err) == connect.CodeUnauthenticated {
			d.s.st.Unauthenticated.Add(1)
		}
		return err
	}
	d.s.st.SyncRPC.Record(time.Since(t0))
	d.setPod(res.Header())
	if o := res.Msg.GetActiveOffer().GetOffer(); o != nil {
		key := "offer:" + o.GetOfferId()
		d.mu.Lock()
		_, seen := d.seen[key]
		if !seen {
			d.seen[key] = time.Now()
		}
		d.mu.Unlock()
		if !seen {
			d.s.st.OffersFromSync.Add(1)
		}
	}
	return nil
}

// connect establishes a working connection, falling back from HTTP/3 to HTTP/2 in auto
// mode the way the app does. It retries with backoff until ctx ends.
func (d *device) connect(ctx context.Context) error {
	cfg := d.s.cfg
	backoff := 500 * time.Millisecond
	for {
		want := cfg.Proto
		if want == "auto" {
			want = "h3"
			d.mu.Lock()
			if time.Now().Before(d.h2Until) {
				want = "h2"
			}
			d.mu.Unlock()
		}
		if d.curProto() != want || d.cl() == nil {
			d.build(want)
		}
		err := d.sync(ctx, cfg.HandshakeTimeout+2*time.Second)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if cfg.Proto == "auto" && want == "h3" && connect.CodeOf(err) != connect.CodeUnauthenticated {
			// UDP blocked or QUIC failing: use HTTP/2 for a while (re-try QUIC after 10 min).
			d.s.st.Fallbacks.Add(1)
			d.mu.Lock()
			d.h2Until = time.Now().Add(10 * time.Minute)
			d.mu.Unlock()
			d.build("h2")
			if d.sync(ctx, cfg.HandshakeTimeout+2*time.Second) == nil {
				return nil
			}
		}
		d.s.st.ConnectFailures.Add(1)
		d.build(d.curProto()) // drop a broken connection
		if err := sleep(ctx, jitter(d.r, backoff)); err != nil {
			return err
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

func jitter(r *rand.Rand, d time.Duration) time.Duration {
	return d/2 + time.Duration(r.Int64N(int64(d/2)+1))
}

func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (d *device) setConnected(on bool) {
	d.mu.Lock()
	was := d.connected
	d.connected = on
	p := d.proto
	d.mu.Unlock()
	if was == on {
		return
	}
	ctr := &d.s.st.ConnectedH2
	if p == "h3" {
		ctr = &d.s.st.ConnectedH3
	}
	if on {
		ctr.Add(1)
	} else {
		ctr.Add(-1)
	}
}

// run is the device's life: connect, subscribe, report locations, reconnect on loss.
func (d *device) run(ctx context.Context) {
	defer func() {
		d.setConnected(false)
		d.mu.Lock()
		if d.closeTr != nil {
			d.closeTr()
		}
		d.mu.Unlock()
	}()
	t0 := time.Now()
	if d.connect(ctx) != nil {
		return
	}
	d.s.st.Connect.Record(time.Since(t0))
	if d.role == "driver" {
		go d.pinger(ctx)
	}
	if d.s.cfg.MigrateEvery > 0 {
		// The report is read once every device is done, so the last check must be too.
		var migrating sync.WaitGroup
		defer migrating.Wait()
		migrating.Go(func() { d.migrator(ctx) })
	}
	backoff := 500 * time.Millisecond
	for ctx.Err() == nil {
		started := time.Now()
		err := d.subscribe(ctx)
		d.setConnected(false)
		if ctx.Err() != nil {
			return
		}
		lostAt := time.Now()
		d.s.st.StreamsLost.Add(1)
		wait := jitter(d.r, backoff)
		hinted := false
		var ce *connect.Error
		if errors.As(err, &ce) {
			if ms, perr := strconv.Atoi(ce.Meta().Get("Reconnect-After-Ms")); perr == nil {
				wait = time.Duration(ms) * time.Millisecond
				hinted = true
				d.s.st.DrainHints.Add(1)
			}
			if ce.Code() == connect.CodeUnauthenticated {
				d.mu.Lock()
				d.token = "" // refresh
				d.mu.Unlock()
			}
		}
		if time.Since(started) > time.Minute {
			backoff = 500 * time.Millisecond
		} else {
			backoff = min(backoff*2, 30*time.Second)
		}
		if sleep(ctx, wait) != nil {
			return
		}
		// With a drain hint the clock starts when the hint expires; otherwise at the loss,
		// so backoff counts as time the driver could not receive offers.
		from := lostAt
		if hinted {
			from = time.Now()
		}
		if d.sync(ctx, d.s.cfg.HandshakeTimeout+2*time.Second) != nil {
			if d.connect(ctx) != nil {
				return
			}
		}
		d.s.st.Reconnect.Record(time.Since(from))
	}
}

// subscribe holds one stream until it ends.
func (d *device) subscribe(ctx context.Context) error {
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	st, err := d.cl().Subscribe(cctx, req(d, &devicev1.SubscribeRequest{LastSeq: d.lastSeq}))
	if err != nil {
		return err
	}
	defer st.Close()
	d.setConnected(true)
	var acks []string
	for st.Receive() {
		e := st.Msg()
		now := time.Now()
		if e.GetSeq() > d.lastSeq {
			d.lastSeq = e.GetSeq()
		}
		switch e.GetType() {
		case "OfferCreated":
			d.onOffer(e, now)
		case "DriverPosition":
			d.s.st.Positions.Add(1)
		}
		if e.GetRequiresAck() {
			acks = append(acks, e.GetMsgId())
			go d.ack(ctx, acks)
			acks = nil
		}
	}
	return st.Err()
}

func (d *device) onOffer(e *devicev1.DeviceEnvelope, now time.Time) {
	var o devicev1.OfferCreated
	_ = proto.Unmarshal(e.GetPayload(), &o)
	key := "offer:" + o.GetOfferId()
	d.mu.Lock()
	_, dup := d.seen[e.GetMsgId()]
	_, viaSync := d.seen[key]
	d.seen[e.GetMsgId()] = now
	d.seen[key] = now
	if len(d.seen) > 512 { // forget old ids
		for k, t := range d.seen {
			if now.Sub(t) > 2*time.Minute {
				delete(d.seen, k)
			}
		}
	}
	d.mu.Unlock()
	if dup {
		d.s.st.OfferDuplicates.Add(1)
		return
	}
	if viaSync {
		return // already shown from Sync; the stream copy is a replay
	}
	d.s.st.Offers.Add(1)
	if e.GetExpiresAtMs() <= now.UnixMilli() {
		d.s.st.OffersExpiredOnArrival.Add(1)
	}
	d.s.st.OfferDelivery.Record(time.Duration(now.UnixMilli()-e.GetServerTimeMs()) * time.Millisecond)
}

func (d *device) ack(ctx context.Context, ids []string) {
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	t0 := time.Now()
	if _, err := d.cl().Ack(cctx, req(d, &devicev1.AckRequest{MsgIds: ids})); err == nil {
		d.s.st.AckRPC.Record(time.Since(t0))
	}
}

// pinger reports GPS points at the interval the server asks for, buffering while offline.
func (d *device) pinger(ctx context.Context) {
	r := rand.New(rand.NewPCG(d.seed, 1))
	interval := d.s.cfg.PingInterval
	next := time.Now().Add(time.Duration(r.Int64N(int64(interval))))
	for {
		if sleep(ctx, time.Until(next)) != nil {
			return
		}
		next = next.Add(interval)
		d.move(r, interval)
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		t0 := time.Now()
		pts := d.buf
		if len(pts) > 600 {
			pts = pts[len(pts)-600:]
		}
		res, err := d.cl().ReportLocations(cctx, req(d, &devicev1.ReportLocationsRequest{Points: pts}))
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			d.s.st.PingErrors.Add(1)
			if len(d.buf) > 3600 { // keep the newest hour at most
				d.buf = d.buf[len(d.buf)-3600:]
			}
			maxInto(&d.s.st.MaxBufferedPoints, int64(len(d.buf)))
			continue
		}
		d.s.st.PingRPC.Record(time.Since(t0))
		d.setPod(res.Header())
		acked := res.Msg.GetAckedUpToSeq()
		keep := d.buf[:0]
		for _, p := range d.buf {
			if p.GetSeq() > acked {
				keep = append(keep, p)
			} else {
				d.s.st.PointsAcked.Add(1)
			}
		}
		d.buf = keep
		if ms := res.Msg.GetNextIntervalMs(); ms >= 500 && ms <= 60000 {
			interval = time.Duration(ms) * time.Millisecond
		}
	}
}

// move advances the driver at about 30 km/h with a wandering heading and queues a point.
func (d *device) move(r *rand.Rand, dt time.Duration) {
	d.heading = math.Mod(d.heading+r.NormFloat64()*20+360, 360)
	speed := 6 + r.Float64()*5
	d.pos = geo.Offset(d.pos, d.heading, speed*dt.Seconds())
	d.ptSeq++
	d.buf = append(d.buf, &devicev1.LocationPoint{
		Seq: d.ptSeq, LatE7: geo.E7(d.pos.Lat), LngE7: geo.E7(d.pos.Lng), AccuracyM: uint32(5 + r.IntN(10)),
		HeadingDeg: uint32(d.heading), SpeedDmps: uint32(speed * 10), RecordedAtMs: time.Now().UnixMilli(),
	})
}

// migrator moves the QUIC connection to a new local address and port every interval,
// then checks that the connection survived on the same pod (S-01 connection-ID routing).
// A migration counts once its check has an answer: one cut off by the end of the run says
// nothing about the connection.
func (d *device) migrator(ctx context.Context) {
	r := rand.New(rand.NewPCG(d.seed, 2))
	every := d.s.cfg.MigrateEvery
	for sleep(ctx, jitter(r, 2*every)) == nil {
		if d.curProto() != "h3" {
			continue
		}
		c := d.qconn.Load()
		if c == nil || c.Context().Err() != nil {
			continue
		}
		kept := d.migrate(ctx, c)
		if !kept && ctx.Err() != nil {
			return
		}
		d.s.st.Migrations.Add(1)
		if kept {
			d.s.st.MigrationsKept.Add(1)
		} else {
			d.s.st.MigrationsFailed.Add(1)
		}
	}
}

// migrate switches c to another path and reports whether a call then used the same
// connection and the same pod.
func (d *device) migrate(ctx context.Context, c *quic.Conn) bool {
	if d.switchPath(ctx, c) != nil {
		return false
	}
	dials := d.dials.Load()
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	res, err := d.cl().Sync(cctx, req(d, &devicev1.SyncRequest{}))
	return err == nil && d.dials.Load() == dials && !d.setPod(res.Header())
}

// switchPath alternates the connection between two extra UDP sockets. quic-go cannot
// close the transport a connection was dialed on without killing it, so a device keeps
// at most three sockets.
func (d *device) switchPath(ctx context.Context, c *quic.Conn) error {
	d.mu.Lock()
	if d.altPaths == nil {
		d.altPaths = map[*quic.Conn][]*quic.Path{}
	}
	for len(d.altTr) < 2 {
		ip := d.s.nextIP()
		udp, err := net.ListenUDP("udp", &net.UDPAddr{IP: ip})
		if err != nil {
			d.mu.Unlock()
			return err
		}
		d.altTr = append(d.altTr, &quic.Transport{Conn: udp})
	}
	paths := d.altPaths[c]
	i := d.altNext % 2
	d.altNext++
	var p *quic.Path
	if i < len(paths) {
		p = paths[i]
	}
	tr := d.altTr[i]
	d.mu.Unlock()
	if p == nil {
		var err error
		if p, err = c.AddPath(tr); err != nil {
			return err
		}
		pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		err = p.Probe(pctx)
		cancel()
		if err != nil {
			return err
		}
		d.mu.Lock()
		d.altPaths[c] = append(d.altPaths[c], p)
		d.mu.Unlock()
	}
	return p.Switch()
}
