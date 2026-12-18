// Command driverphone is a driver's phone for the Postman collection (api/postman): it holds the
// device gateway's stream, reports locations, acks must-see frames, and takes orders over a small
// HTTP API on localhost, so a collection run can go online, take an offer and drive a trip the way
// the app would. `make driver-phone` starts it; the collection drives it (docs/06-delivery/local-stack.md).
//
//	POST   /session  {"token":"…","lat":3.15,"lng":101.70}   become this driver's phone at this point
//	GET    /offer?trip_id=…&wait_ms=60000                    the next offer (for that trip): offer_id, traceparent
//	GET    /ride-check?trip_id=…&wait_ms=…                    the next "Are you OK?" prompt: check_id
//	POST   /drive    {"lat":…,"lng":…,"road":true}           drive there (by road, or straight), 20 m a report;
//	                                                          answers {"final_seq": n} once the gateway acked it
//	POST   /mock     {"on":true}                              mark the next reports as from a mock-location app
//	GET    /state                                             connected, acked_up_to, frames seen
//	DELETE /session                                           hang up
//
// Frames print as JSON lines without coordinates, as tools/deviceapp does. Local only: it listens
// on 127.0.0.1 and skips the gateway's certificate check.
package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
	"github.com/h2a26/go/gen/rh/device/v1/devicev1connect"
	safetyv1 "github.com/h2a26/go/gen/rh/safety/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/geo"
	"github.com/h2a26/go/internal/valhalla"
)

func main() {
	log.SetFlags(0)
	listen := flag.String("listen", "127.0.0.1:9799", "control API address")
	target := flag.String("target", "localhost:9700", "device gateway host:port")
	valhallaURL := flag.String("valhalla", "http://localhost:8002", "Valhalla, for driving by road")
	flag.Parse()

	tlsConf := &tls.Config{MinVersion: tls.VersionTLS13, InsecureSkipVerify: true} // local self-signed gateway
	client := devicev1connect.NewDeviceServiceClient(&http.Client{Transport: &http.Transport{
		TLSClientConfig: tlsConf, ForceAttemptHTTP2: true}}, "https://"+*target)
	p := &phone{client: client, maps: valhalla.NewClient(*valhallaURL, 2), offers: newQueue(), checks: newQueue()}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /session", p.startSession)
	mux.HandleFunc("DELETE /session", p.endSession)
	mux.HandleFunc("GET /offer", p.next(p.offers))
	mux.HandleFunc("GET /ride-check", p.next(p.checks))
	mux.HandleFunc("POST /drive", p.drive)
	mux.HandleFunc("POST /mock", p.setMock)
	mux.HandleFunc("GET /state", p.state)
	srv := &http.Server{Addr: *listen, Handler: mux, ReadHeaderTimeout: 5 * time.Second}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	go func() {
		<-ctx.Done()
		p.hangUp()
		_ = srv.Shutdown(context.Background())
	}()
	emit(map[string]any{"listening": *listen, "gateway": *target})
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		log.Fatal("driverphone: ", err)
	}
}

type phone struct {
	client devicev1connect.DeviceServiceClient
	maps   *valhalla.Client

	mu      sync.Mutex
	token   string
	cancel  context.CancelFunc
	driving sync.Mutex // one drive at a time

	pos       atomic.Pointer[[2]float64]
	mock      atomic.Bool
	ackedUpTo atomic.Uint64
	connected atomic.Bool
	frames    sync.Map // type → *atomic.Int64

	offers, checks *queue
}

func (p *phone) auth(h http.Header) {
	p.mu.Lock()
	defer p.mu.Unlock()
	h.Set("Authorization", "Bearer "+p.token)
}

func (p *phone) startSession(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token string  `json:"token"`
		Lat   float64 `json:"lat"`
		Lng   float64 `json:"lng"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Token == "" || in.Lat == 0 || in.Lng == 0 {
		http.Error(w, `want {"token","lat","lng"}`, http.StatusBadRequest)
		return
	}
	p.hangUp()
	ctx, cancel := context.WithCancel(context.Background())
	p.mu.Lock()
	p.token, p.cancel = in.Token, cancel
	p.mu.Unlock()
	p.pos.Store(&[2]float64{in.Lat, in.Lng})
	p.mock.Store(false)
	p.offers.reset()
	p.checks.reset()
	go p.subscribe(ctx)
	go p.report(ctx)
	emit(map[string]any{"session": "started"})
	reply(w, map[string]any{"ok": true})
}

func (p *phone) endSession(w http.ResponseWriter, _ *http.Request) {
	p.hangUp()
	reply(w, map[string]any{"ok": true})
}

func (p *phone) hangUp() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cancel != nil {
		p.cancel()
		p.cancel = nil
		emit(map[string]any{"session": "ended"})
	}
	p.connected.Store(false)
}

// subscribe holds the stream, reconnecting as the gateway asks, and acks what must be acked.
func (p *phone) subscribe(ctx context.Context) {
	var last uint64
	for ctx.Err() == nil {
		req := connect.NewRequest(&devicev1.SubscribeRequest{LastSeq: last})
		p.auth(req.Header())
		st, err := p.client.Subscribe(ctx, req)
		if err == nil {
			p.connected.Store(true)
			for st.Receive() {
				e := st.Msg()
				last = max(last, e.GetSeq())
				p.frame(e)
				if e.GetRequiresAck() {
					a := connect.NewRequest(&devicev1.AckRequest{MsgIds: []string{e.GetMsgId()}})
					p.auth(a.Header())
					_, _ = p.client.Ack(ctx, a)
				}
			}
			err = st.Err()
			_ = st.Close()
			p.connected.Store(false)
		}
		if ctx.Err() != nil {
			return
		}
		wait := time.Second
		var ce *connect.Error
		if errors.As(err, &ce) {
			if ms, perr := strconv.Atoi(ce.Meta().Get("reconnect-after-ms")); perr == nil {
				wait = time.Duration(ms) * time.Millisecond
			}
			if ce.Code() == connect.CodeUnauthenticated {
				emit(map[string]any{"stream_end": ce.Error(), "hint": "the token expired: POST /session again"})
				return
			}
		}
		emit(map[string]any{"stream_end": fmt.Sprint(err), "reconnect_in_ms": wait.Milliseconds()})
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// frame counts a frame, queues offers and ride checks for the control API, and prints it
// without coordinates.
func (p *phone) frame(e *devicev1.DeviceEnvelope) {
	c, _ := p.frames.LoadOrStore(e.GetType(), new(atomic.Int64))
	c.(*atomic.Int64).Add(1)
	v := map[string]any{"type": e.GetType(), "seq": e.GetSeq()}
	switch e.GetType() {
	case "OfferCreated":
		var o devicev1.OfferCreated
		if proto.Unmarshal(e.GetPayload(), &o) == nil {
			item := map[string]any{"offer_id": o.GetOfferId(), "trip_id": o.GetTripId(), "traceparent": e.GetTraceparent(),
				"countdown_s": o.GetCountdownS(), "est_earnings_sen": o.GetEstEarningsSen()}
			p.offers.push(o.GetTripId(), item)
			v["offer"] = item
		}
	case "RideCheckPrompted":
		var rc safetyv1.RideCheckPrompted
		if proto.Unmarshal(e.GetPayload(), &rc) == nil {
			item := map[string]any{"check_id": rc.GetCheckId(), "trip_id": rc.GetTripId(), "kind": rc.GetKind()}
			p.checks.push(rc.GetTripId(), item)
			v["ride_check"] = item
		}
	case "TripUpdated":
		var tu tripv1.TripUpdated
		if proto.Unmarshal(e.GetPayload(), &tu) == nil {
			v["trip"] = map[string]any{"trip_id": tu.GetTripId(), "state": tu.GetState()}
		}
	}
	emit(v)
}

// report sends the current position at the interval the gateway asks for (at most 2 s), keeping
// unacked points to resend, and records how far the gateway has acked.
func (p *phone) report(ctx context.Context) {
	seq := uint64(time.Now().UnixMilli())
	interval := time.Second
	var pending []*devicev1.LocationPoint
	for ctx.Err() == nil {
		seq++
		at := p.pos.Load()
		pending = append(pending, &devicev1.LocationPoint{Seq: seq, LatE7: int32(at[0] * 1e7), LngE7: int32(at[1] * 1e7),
			AccuracyM: 5, RecordedAtMs: time.Now().UnixMilli(), IsMock: p.mock.Load()})
		req := connect.NewRequest(&devicev1.ReportLocationsRequest{Points: pending})
		p.auth(req.Header())
		if res, err := p.client.ReportLocations(ctx, req); err == nil {
			acked := res.Msg.GetAckedUpToSeq()
			n := 0
			for n < len(pending) && pending[n].GetSeq() <= acked {
				n++
			}
			pending = pending[n:]
			p.ackedUpTo.Store(acked)
			if ms := res.Msg.GetNextIntervalMs(); ms > 0 {
				interval = time.Duration(ms) * time.Millisecond
			}
		} else if ctx.Err() == nil {
			emit(map[string]any{"report_error": err.Error(), "buffered": len(pending)})
		}
		select {
		case <-ctx.Done():
		case <-time.After(min(interval, 2*time.Second)):
		}
	}
}

// drive moves the phone to the point in 20 m steps, each once the gateway acked a report from the
// step before: at most ~150 km/h, under location's spoofing threshold. By road it follows Valhalla's
// route, as a real drive would, so the trace map-matches for the final fare.
func (p *phone) drive(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Lat  float64 `json:"lat"`
		Lng  float64 `json:"lng"`
		Road bool    `json:"road"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Lat == 0 || in.Lng == 0 {
		http.Error(w, `want {"lat","lng","road"}`, http.StatusBadRequest)
		return
	}
	if !p.connected.Load() {
		http.Error(w, "no session: POST /session first", http.StatusConflict)
		return
	}
	p.driving.Lock()
	defer p.driving.Unlock()
	cur := *p.pos.Load()
	to := geo.Point{Lat: in.Lat, Lng: in.Lng}
	path := []geo.Point{{Lat: cur[0], Lng: cur[1]}}
	if in.Road {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		rt, err := p.maps.Route(ctx, []geo.Point{path[0], to}, "auto", time.Time{})
		cancel()
		if err != nil || len(rt.Shape) < 2 {
			http.Error(w, fmt.Sprintf("route: %v", err), http.StatusBadGateway)
			return
		}
		path = append(path, rt.Shape...)
	}
	path = append(path, to)
	steps := geo.Densify(path, 20)[1:]
	emit(map[string]any{"drive": "started", "steps": len(steps)})
	for _, s := range steps {
		p.pos.Store(&[2]float64{s.Lat, s.Lng})
		if err := p.awaitAcks(r.Context(), 1); err != nil {
			http.Error(w, err.Error(), http.StatusGatewayTimeout)
			return
		}
	}
	if err := p.awaitAcks(r.Context(), 2); err != nil { // one surely sent from the end point
		http.Error(w, err.Error(), http.StatusGatewayTimeout)
		return
	}
	emit(map[string]any{"drive": "arrived", "final_seq": p.ackedUpTo.Load()})
	reply(w, map[string]any{"final_seq": p.ackedUpTo.Load(), "steps": len(steps)})
}

func (p *phone) awaitAcks(ctx context.Context, n uint64) error {
	from := p.ackedUpTo.Load()
	deadline := time.Now().Add(15 * time.Second)
	for p.ackedUpTo.Load() < from+n {
		if time.Now().After(deadline) || ctx.Err() != nil {
			return fmt.Errorf("the gateway acked %d of %d reports in 15 s", p.ackedUpTo.Load()-from, n)
		}
		time.Sleep(50 * time.Millisecond)
	}
	return nil
}

func (p *phone) setMock(w http.ResponseWriter, r *http.Request) {
	var in struct {
		On bool `json:"on"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, `want {"on"}`, http.StatusBadRequest)
		return
	}
	p.mock.Store(in.On)
	emit(map[string]any{"mock_location": in.On})
	reply(w, map[string]any{"mock": in.On})
}

func (p *phone) state(w http.ResponseWriter, _ *http.Request) {
	frames := map[string]int64{}
	p.frames.Range(func(k, v any) bool { frames[k.(string)] = v.(*atomic.Int64).Load(); return true })
	reply(w, map[string]any{"connected": p.connected.Load(), "acked_up_to": p.ackedUpTo.Load(),
		"mock": p.mock.Load(), "frames": frames})
}

// next answers the next queued item (for a trip, when trip_id is given), waiting up to wait_ms.
func (p *phone) next(q *queue) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		wait := 60 * time.Second
		if ms, err := strconv.Atoi(r.URL.Query().Get("wait_ms")); err == nil && ms > 0 {
			wait = time.Duration(ms) * time.Millisecond
		}
		ctx, cancel := context.WithTimeout(r.Context(), wait)
		defer cancel()
		item, ok := q.take(ctx, r.URL.Query().Get("trip_id"))
		if !ok {
			http.Error(w, "nothing arrived in time", http.StatusNotFound)
			return
		}
		reply(w, item)
	}
}

// queue holds items by trip until the control API takes them.
type queue struct {
	mu     sync.Mutex
	items  []queued
	notify chan struct{}
}

type queued struct {
	trip string
	item map[string]any
}

func newQueue() *queue { return &queue{notify: make(chan struct{})} }

func (q *queue) reset() {
	q.mu.Lock()
	q.items = nil
	q.mu.Unlock()
}

func (q *queue) push(trip string, item map[string]any) {
	q.mu.Lock()
	q.items = append(q.items, queued{trip, item})
	close(q.notify)
	q.notify = make(chan struct{})
	q.mu.Unlock()
}

func (q *queue) take(ctx context.Context, trip string) (map[string]any, bool) {
	for {
		q.mu.Lock()
		for i, it := range q.items {
			if trip == "" || it.trip == trip {
				q.items = append(q.items[:i], q.items[i+1:]...)
				q.mu.Unlock()
				return it.item, true
			}
		}
		ch := q.notify
		q.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, false
		case <-ch:
		}
	}
}

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

var out = json.NewEncoder(os.Stdout)

func emit(v map[string]any) {
	v["ts"] = time.Now().Format("15:04:05.000")
	_ = out.Encode(v)
}
