// Package deviceapi serves rh.device.v1.DeviceService to the apps (gateway TSD §2, §3.4–§3.7)
// over the Connect protocol on HTTP/3 and HTTP/2.
package deviceapi

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"google.golang.org/protobuf/proto"

	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
	"github.com/h2a26/go/gen/rh/device/v1/devicev1connect"
	locationv1 "github.com/h2a26/go/gen/rh/location/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/authn"
	"github.com/h2a26/go/internal/clock"
	"github.com/h2a26/go/internal/edge"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/services/device-gateway/internal/hub"
)

// Limits and timings (gateway TSD §2–§3).
const (
	MaxPoints      = 600
	MaxAcks        = 100
	SyncDeadline   = 500 * time.Millisecond
	StreamLifetime = 30 * time.Minute // jittered by up to 10% so streams do not end together
	IntervalIdle   = 4 * time.Second
	IntervalTrip   = 2 * time.Second
	// phaseKept is how long a trip state counts without news: longer than a long ride.
	phaseKept = 6 * time.Hour
	// The Malaysia bounding box plus about 50 km (gateway TSD §3.4).
	minLatE7, maxLatE7 = 4_000_000, 79_000_000
	minLngE7, maxLngE7 = 991_000_000, 1_197_000_000
)

// Roles in the token.
const (
	RoleDriver = "driver"
	RoleRider  = "rider"
)

// Config are the server's settings.
type Config struct {
	Pod    string // this pod's internal address, registered in conn:{user}
	Clock  clock.Clock
	Limits Limits
}

// Limit is a token bucket's rate per second and burst; the zero Limit refuses nothing.
type Limit struct{ PerSec, Burst float64 }

// Limits are per device (gateway TSD §8).
type Limits struct {
	Reports Limit // ReportLocations
	Opens   Limit // Subscribe and Sync, which an app calls when it starts or reconnects
	Acks    Limit
}

// DefaultLimits are several times what the apps do: a batch of points every 2 s, one
// Subscribe and one Sync per connection, an Ack per frame. The bursts cover a phone coming
// back after a tunnel.
func DefaultLimits() Limits {
	return Limits{Reports: Limit{2, 30}, Opens: Limit{1, 20}, Acks: Limit{5, 50}}
}

// Server implements devicev1connect.DeviceServiceHandler.
type Server struct {
	cfg      Config
	verifier Verifier
	edge     Edge
	hub      *hub.Hub
	pings    Pings
	acks     Acks
	peers    Peers
	views    Views

	mu      sync.Mutex
	devices map[string]*device   // per device: last acked ping seq, rate limits
	written map[string]time.Time // msg_id → when an ack-requiring frame was written
	phase   map[string]phase     // user → latest trip state seen in a TripUpdated frame

	m struct {
		points, frames  metric.Int64Counter
		frameDelay      metric.Float64Histogram
		streams, closes metric.Int64Counter
	}
}

type device struct {
	lastSeq              uint64
	reports, opens, acks bucket
	seen                 time.Time
}

type phase struct {
	state string
	at    time.Time
}

// Deps are the server's collaborators.
type Deps struct {
	Verifier Verifier
	Edge     Edge
	Hub      *hub.Hub
	Pings    Pings
	Acks     Acks
	Peers    Peers
	Views    Views
}

// New wires a server.
func New(cfg Config, d Deps) *Server {
	if cfg.Clock == nil {
		cfg.Clock = clock.System{}
	}
	s := &Server{cfg: cfg, verifier: d.Verifier, edge: d.Edge, hub: d.Hub, pings: d.Pings, acks: d.Acks, peers: d.Peers,
		views: d.Views, devices: map[string]*device{}, written: map[string]time.Time{}, phase: map[string]phase{}}
	m := otel.Meter("github.com/h2a26/go/services/device-gateway")
	s.m.points, _ = m.Int64Counter("rh_gateway_points_total", metric.WithDescription("Location points by result"))
	s.m.frames, _ = m.Int64Counter("rh_gateway_frames_total", metric.WithDescription("Frames written, by type"))
	s.m.frameDelay, _ = m.Float64Histogram("rh_gateway_frame_delay_seconds", metric.WithUnit("s"),
		metric.WithDescription("From the producer's server_time to the frame written on the stream"),
		metric.WithExplicitBucketBoundaries(0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5))
	s.m.streams, _ = m.Int64Counter("rh_gateway_streams_opened_total", metric.WithDescription("Subscribe streams opened, by protocol"))
	s.m.closes, _ = m.Int64Counter("rh_gateway_stream_closes_total", metric.WithDescription("Stream closes by reason"))
	return s
}

var _ devicev1connect.DeviceServiceHandler = (*Server)(nil)

// Handler is the Connect handler with the gateway's interceptor.
func (s *Server) Handler() (string, http.Handler) {
	return devicev1connect.NewDeviceServiceHandler(s, connect.WithInterceptors(Observability{}))
}

func (s *Server) now() time.Time { return s.cfg.Clock.Now() }

func (s *Server) auth(ctx context.Context, h http.Header) (*authn.Claims, error) {
	tok, ok := strings.CutPrefix(h.Get("Authorization"), "Bearer ")
	if !ok || tok == "" {
		return nil, apperr.New(apperr.Unauthenticated, authn.ReasonTokenInvalid, "authorization must be a Bearer token")
	}
	return s.verifier.Verify(ctx, tok, false)
}

// deviceOf is the caller's per-device state; the device is the token's, else the user.
func (s *Server) deviceOf(c *authn.Claims) *device {
	id := cmp.Or(c.DeviceID, c.Subject)
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.devices[id]
	if d == nil {
		l := s.cfg.Limits
		d = &device{reports: bucket{Limit: l.Reports}, opens: bucket{Limit: l.Opens}, acks: bucket{Limit: l.Acks}}
		s.devices[id] = d
	}
	d.seen = s.now()
	return d
}

func (s *Server) allow(b func(*device) *bucket, d *device) error {
	s.mu.Lock()
	ok := b(d).take(s.now())
	s.mu.Unlock()
	if !ok {
		return connect.NewError(connect.CodeResourceExhausted, errors.New("too many requests"))
	}
	return nil
}

// ReportLocations produces a driver's points to Kafka (gateway TSD §3.4). Points at or below
// the last acked seq are repeats; points outside the service area are acked and dropped.
func (s *Server) ReportLocations(ctx context.Context, req *connect.Request[devicev1.ReportLocationsRequest]) (*connect.Response[devicev1.ReportLocationsResponse], error) {
	c, err := s.auth(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	if c.Role != RoleDriver {
		return nil, apperr.New(apperr.PermissionDenied, "", "only drivers report locations")
	}
	pts := req.Msg.GetPoints()
	if len(pts) == 0 || len(pts) > MaxPoints {
		return nil, apperr.New(apperr.Invalid, "", "1..600 points")
	}
	d := s.deviceOf(c)
	if err := s.allow(func(d *device) *bucket { return &d.reports }, d); err != nil {
		return nil, err
	}
	pts = slices.Clone(pts)
	slices.SortFunc(pts, func(a, b *devicev1.LocationPoint) int { return cmp.Compare(a.GetSeq(), b.GetSeq()) })
	s.mu.Lock()
	last := d.lastSeq
	s.mu.Unlock()

	now := s.now()
	proto := protoOf(ctx)
	var send []*locationv1.LocationPing
	var seqs []uint64 // seq of each point in order, produced or dropped
	var produced []bool
	for _, p := range pts {
		if p.GetSeq() <= last || (len(seqs) > 0 && p.GetSeq() == seqs[len(seqs)-1]) {
			s.m.points.Add(ctx, 1, metric.WithAttributes(attribute.String("result", "repeat")))
			continue
		}
		seqs = append(seqs, p.GetSeq())
		if !inArea(p) {
			produced = append(produced, false)
			s.m.points.Add(ctx, 1, metric.WithAttributes(attribute.String("result", "out_of_area")))
			continue
		}
		produced = append(produced, true)
		send = append(send, &locationv1.LocationPing{DriverId: c.Subject, DeviceId: c.DeviceID, Point: p,
			GwReceivedAtMs: now.UnixMilli(), Proto: proto})
	}
	ok := len(send)
	if len(send) > 0 {
		ok, err = s.pings.Produce(ctx, send)
	}
	s.m.points.Add(ctx, int64(ok), metric.WithAttributes(attribute.String("result", "produced")))
	// acked = the highest seq of the contiguous prefix that is durable (or dropped).
	acked, n := last, 0
	for i, seq := range seqs {
		if produced[i] {
			if n == ok {
				break
			}
			n++
		}
		acked = seq
	}
	s.mu.Lock()
	if acked > d.lastSeq {
		d.lastSeq = acked
	}
	s.mu.Unlock()
	if err != nil {
		slog.WarnContext(ctx, "pings not produced", obs.DriverID(c.Subject), "produced", ok, "points", len(send), obs.Err(err))
		if acked == last {
			return nil, apperr.Wrap(apperr.Unavailable, "", err) // the app keeps buffering
		}
	}
	return connect.NewResponse(&devicev1.ReportLocationsResponse{AckedUpToSeq: acked,
		NextIntervalMs: uint32(s.interval(c.Subject).Milliseconds())}), nil
}

func inArea(p *devicev1.LocationPoint) bool {
	return p.GetLatE7() >= minLatE7 && p.GetLatE7() <= maxLatE7 && p.GetLngE7() >= minLngE7 && p.GetLngE7() <= maxLngE7
}

// interval is the ping interval for the driver: faster while a trip is active.
func (s *Server) interval(user string) time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch s.phase[user].state {
	case "DRIVER_ASSIGNED", "DRIVER_ARRIVED", "ON_TRIP":
		return IntervalTrip
	}
	return IntervalIdle
}

// Observe notes what a frame says about its user before it is written: the trip phase that
// sets the ping interval.
func (s *Server) Observe(user string, e *devicev1.DeviceEnvelope) {
	if e.GetType() != "TripUpdated" {
		return
	}
	var t tripv1.TripUpdated
	if proto.Unmarshal(e.GetPayload(), &t) != nil {
		return
	}
	s.mu.Lock()
	s.phase[user] = phase{t.GetState(), s.now()}
	s.mu.Unlock()
}

// Subscribe holds the user's downstream stream (gateway TSD §3.5): register it, replay the
// inbox after last_seq and the latest collapsible frames, then write live frames until the
// stream is replaced, drained, revoked, slow or too old.
func (s *Server) Subscribe(ctx context.Context, req *connect.Request[devicev1.SubscribeRequest], out *connect.ServerStream[devicev1.DeviceEnvelope]) error {
	c, err := s.auth(ctx, req.Header())
	if err != nil {
		return err
	}
	if err := s.allow(func(d *device) *bucket { return &d.opens }, s.deviceOf(c)); err != nil {
		return err
	}
	proto := protoOf(ctx)
	now := s.now()
	epoch, prev, err := s.edge.Register(ctx, c.Subject, edge.Conn{Pod: s.cfg.Pod, DeviceID: c.DeviceID, Proto: proto, Since: now})
	if err != nil {
		return apperr.Wrap(apperr.Unavailable, "", err)
	}
	if prev.Pod != "" && prev.Pod != s.cfg.Pod {
		go func() { // best effort: the old pod also notices at its next refresh
			pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer cancel()
			if err := s.peers.Disconnect(pctx, prev.Pod, c.Subject, epoch); err != nil {
				slog.WarnContext(pctx, "previous pod not told to close its stream", obs.Err(err))
			}
		}()
	}
	st, ok := s.hub.Add(c.Subject, c.SID, epoch)
	if !ok {
		_ = s.edge.Unregister(context.WithoutCancel(ctx), c.Subject, epoch)
		return drainErr(time.Duration(rand.Int64N(int64(5 * time.Second))))
	}
	s.m.streams.Add(ctx, 1, metric.WithAttributes(attribute.String("proto", proto)))
	reason := "client"
	defer func() {
		s.hub.Remove(st)
		_ = s.edge.Unregister(context.WithoutCancel(ctx), c.Subject, epoch)
		s.m.closes.Add(context.WithoutCancel(ctx), 1, metric.WithAttributes(attribute.String("reason", reason)))
		slog.InfoContext(ctx, "stream closed", "user_id", c.Subject, "epoch", epoch, "reason", reason, "proto", proto)
	}()
	slog.InfoContext(ctx, "stream opened", "user_id", c.Subject, "epoch", epoch, "proto", proto, "last_seq", req.Msg.GetLastSeq())

	replay, err := s.replay(ctx, c.Subject, req.Msg.GetLastSeq())
	if err != nil {
		reason = "replay_failed"
		return apperr.Wrap(apperr.Unavailable, "", err)
	}
	// Send the response headers now: clients wait for them before the first frame, which may
	// be minutes away.
	if err := out.Send(nil); err != nil {
		reason = "write_failed"
		return err
	}
	var sent uint64
	write := func(e *devicev1.DeviceEnvelope) error {
		if e.GetSeq() != 0 && e.GetSeq() <= sent {
			return nil // already replayed
		}
		if err := out.Send(e); err != nil {
			return err
		}
		sent = max(sent, e.GetSeq())
		s.wrote(ctx, e)
		return nil
	}
	for _, e := range replay {
		if err := write(e); err != nil {
			reason = "write_failed"
			return err
		}
	}

	refresh := time.NewTicker(edge.RefreshEvery)
	defer refresh.Stop()
	life := StreamLifetime - time.Duration(rand.Int64N(int64(StreamLifetime/10)))
	lifetime := time.NewTimer(life)
	defer lifetime.Stop()
	var expiry <-chan time.Time
	if c.ExpiresAt != nil {
		t := time.NewTimer(max(c.ExpiresAt.Sub(now), 0) + authn.Leeway)
		defer t.Stop()
		expiry = t.C
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case e := <-st.Frames:
			if err := write(e); err != nil {
				reason = "write_failed"
				return err
			}
		case cl := <-st.Done:
			reason = cl.Reason
			return closedErr(cl)
		case <-refresh.C:
			ok, err := s.edge.Refresh(ctx, c.Subject, epoch)
			if err == nil && !ok {
				reason = hub.ReasonReplaced
				return closedErr(hub.Closed{Reason: hub.ReasonReplaced})
			}
		case <-lifetime.C:
			reason = hub.ReasonLifetime
			return closedErr(hub.Closed{Reason: hub.ReasonLifetime})
		case <-expiry:
			reason = hub.ReasonExpired
			return closedErr(hub.Closed{Reason: hub.ReasonExpired})
		}
	}
}

// replay is the inbox after last plus the latest collapsible frames, in seq order.
func (s *Server) replay(ctx context.Context, user string, last uint64) ([]*devicev1.DeviceEnvelope, error) {
	now := s.now()
	inbox, err := s.edge.Inbox(ctx, user, last, now)
	if err != nil {
		return nil, err
	}
	latest, err := s.edge.Last(ctx, user, now)
	if err != nil {
		return nil, err
	}
	for _, e := range latest {
		if e.GetSeq() > last {
			inbox = append(inbox, e)
		}
	}
	slices.SortFunc(inbox, func(a, b *devicev1.DeviceEnvelope) int { return cmp.Compare(a.GetSeq(), b.GetSeq()) })
	return inbox, nil
}

// wrote records a frame written: metrics, and the write time of frames the app acks.
func (s *Server) wrote(ctx context.Context, e *devicev1.DeviceEnvelope) {
	now := s.now()
	s.m.frames.Add(ctx, 1, metric.WithAttributes(attribute.String("type", e.GetType())))
	if e.GetServerTimeMs() > 0 {
		s.m.frameDelay.Record(ctx, float64(now.UnixMilli()-e.GetServerTimeMs())/1000,
			metric.WithAttributes(attribute.String("type", e.GetType())))
	}
	if e.GetRequiresAck() {
		s.mu.Lock()
		if _, ok := s.written[e.GetMsgId()]; !ok {
			s.written[e.GetMsgId()] = now
		}
		s.mu.Unlock()
	}
}

func closedErr(c hub.Closed) error {
	switch c.Reason {
	case hub.ReasonReplaced:
		return connect.NewError(connect.CodeAborted, errors.New("replaced by a newer stream"))
	case hub.ReasonRevoked:
		return apperr.New(apperr.Unauthenticated, authn.ReasonSessionRevoked, "session revoked")
	case hub.ReasonExpired:
		return apperr.New(apperr.Unauthenticated, authn.ReasonTokenExpired, "access token expired")
	case hub.ReasonDrain:
		return drainErr(c.ReconnectAfter)
	}
	return drainErr(0) // slow or lifetime: reconnect now
}

// drainErr ends a stream with UNAVAILABLE and the reconnect-after-ms trailer (gateway TSD §3.8).
func drainErr(after time.Duration) error {
	e := connect.NewError(connect.CodeUnavailable, errors.New("reconnect"))
	e.Meta().Set("reconnect-after-ms", strconv.FormatInt(after.Milliseconds(), 10))
	return e
}

// Sync is the app's state after a reconnect (gateway TSD §3.6): what is known within 500 ms,
// with stale flags for what is not.
func (s *Server) Sync(ctx context.Context, req *connect.Request[devicev1.SyncRequest]) (*connect.Response[devicev1.SyncResponse], error) {
	c, err := s.auth(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	if err := s.allow(func(d *device) *bucket { return &d.opens }, s.deviceOf(c)); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, SyncDeadline)
	defer cancel()
	driver := c.Role == RoleDriver
	var (
		wg      sync.WaitGroup
		trip    *devicev1.TripView
		offer   *devicev1.ActiveOffer
		online  bool
		tripErr error
		offErr  error
		onErr   error
	)
	wg.Go(func() { trip, tripErr = s.views.ActiveTrip(ctx, c.Subject) })
	if driver {
		wg.Go(func() { offer, offErr = s.views.ActiveOffer(ctx, c.Subject) })
		wg.Go(func() { online, onErr = s.views.Online(ctx, c.Subject) })
	}
	wg.Wait()
	res := &devicev1.SyncResponse{ServerTimeMs: s.now().UnixMilli()}
	if tripErr != nil {
		trip = &devicev1.TripView{Stale: true}
		slog.WarnContext(ctx, "sync: trip unknown", obs.Err(tripErr))
	}
	res.ActiveTrip = trip
	if trip != nil && trip.GetState() != "" {
		s.mu.Lock()
		s.phase[c.Subject] = phase{trip.GetState(), s.now()}
		s.mu.Unlock()
	}
	if driver {
		if offErr != nil {
			offer = &devicev1.ActiveOffer{Stale: true}
			slog.WarnContext(ctx, "sync: offer unknown", obs.Err(offErr))
		}
		res.ActiveOffer = offer
		st := &devicev1.DriverState{Stale: onErr != nil || tripErr != nil || offErr != nil}
		switch {
		case trip != nil && trip.GetTripId() != "":
			st.State = "ON_TRIP"
		case offer != nil && offer.GetOffer() != nil:
			st.State = "OFFERED"
		case online:
			st.State = "AVAILABLE"
		default:
			st.State = "OFFLINE"
		}
		res.DriverState = st
	}
	return connect.NewResponse(res), nil
}

// Ack removes frames from the inbox (gateway TSD §3.7). An acked offer frame tells
// dispatch when the offer reached the driver, which starts its countdown.
func (s *Server) Ack(ctx context.Context, req *connect.Request[devicev1.AckRequest]) (*connect.Response[devicev1.AckResponse], error) {
	c, err := s.auth(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	if err := s.allow(func(d *device) *bucket { return &d.acks }, s.deviceOf(c)); err != nil {
		return nil, err
	}
	ids := req.Msg.GetMsgIds()
	if len(ids) == 0 || len(ids) > MaxAcks {
		return nil, apperr.New(apperr.Invalid, "", "1..100 msg_ids")
	}
	removed, err := s.edge.RemoveInbox(ctx, c.Subject, ids)
	if err != nil {
		return nil, apperr.Wrap(apperr.Unavailable, "", err)
	}
	for _, e := range removed {
		s.mu.Lock()
		at, ok := s.written[e.GetMsgId()]
		delete(s.written, e.GetMsgId())
		s.mu.Unlock()
		if e.GetType() != "OfferCreated" {
			continue
		}
		if !ok {
			at = s.now() // written by another pod: the ack time is the closest we know
		}
		var o devicev1.OfferCreated
		if proto.Unmarshal(e.GetPayload(), &o) != nil {
			continue
		}
		a := &devicev1.DeliveryAcked{UserId: c.Subject, MsgId: e.GetMsgId(), OfferId: o.GetOfferId(), DeliveredAtMs: at.UnixMilli()}
		if err := s.acks.DeliveryAcked(ctx, a); err != nil {
			// The offer then runs to its hard cap instead of the countdown: safe, only shorter.
			slog.WarnContext(ctx, "delivery ack not produced", obs.OfferID(o.GetOfferId()), obs.Err(err))
		}
	}
	return connect.NewResponse(&devicev1.AckResponse{}), nil
}

// Sweep forgets idle devices and write times nobody acked; call it every minute.
func (s *Server) Sweep() {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, d := range s.devices {
		if now.Sub(d.seen) > 15*time.Minute {
			delete(s.devices, id)
		}
	}
	for user, p := range s.phase {
		if now.Sub(p.at) > phaseKept {
			delete(s.phase, user)
		}
	}
	for id, at := range s.written {
		if now.Sub(at) > 10*time.Minute {
			delete(s.written, id)
		}
	}
}

// bucket is a token bucket; callers hold Server.mu.
type bucket struct {
	Limit
	tokens float64
	at     time.Time
}

func (b *bucket) take(now time.Time) bool {
	if b.PerSec <= 0 {
		return true
	}
	if b.at.IsZero() {
		b.tokens = b.Burst
	} else {
		b.tokens = min(b.Burst, b.tokens+now.Sub(b.at).Seconds()*b.PerSec)
	}
	b.at = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

type protoKey struct{}

// WithProto records the HTTP version of the request (h3 or h2) for the registry and pings.
func WithProto(ctx context.Context, p string) context.Context {
	return context.WithValue(ctx, protoKey{}, p)
}

func protoOf(ctx context.Context) string {
	if p, ok := ctx.Value(protoKey{}).(string); ok {
		return p
	}
	return "h2"
}
