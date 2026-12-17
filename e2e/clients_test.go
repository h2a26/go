//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
	"github.com/h2a26/go/gen/rh/device/v1/devicev1connect"
)

// result is an HTTP answer: status, headers and the raw body.
type result struct {
	status int
	header http.Header
	body   []byte
}

// problem is the RFC 9457 body of a refusal.
type problem struct {
	Type   string `json:"type"`
	Status int    `json:"status"`
	Detail string `json:"detail"`
}

func (r result) problem() problem {
	var p problem
	_ = json.Unmarshal(r.body, &p)
	return p
}

func (r result) String() string { return fmt.Sprintf("%d %s", r.status, bytes.TrimSpace(r.body)) }

// expect fails the test unless the status is want, then decodes the body into out.
func (r result) expect(t *testing.T, want int, out any) {
	t.Helper()
	if r.status != want {
		t.Fatalf("want %d, got %s", want, r)
	}
	if out != nil {
		if err := json.Unmarshal(r.body, out); err != nil {
			t.Fatalf("decode %T: %v in %s", out, err, r.body)
		}
	}
}

// refused fails the test unless the answer is a Problem of status and type.
func (r result) refused(t *testing.T, status int, typ string) {
	t.Helper()
	if p := r.problem(); r.status != status || p.Type != typ {
		t.Fatalf("want %d %s, got %s", status, typ, r)
	}
}

// opt changes one request.
type opt func(*http.Request)

func withKey(k string) opt { return func(r *http.Request) { r.Header.Set("Idempotency-Key", k) } }
func withHeader(k, v string) opt {
	return func(r *http.Request) { r.Header.Set(k, v) }
}

var plain = &http.Client{Timeout: 15 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func send(t *testing.T, method, u string, body any, prep func(*http.Request), opts ...opt) result {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, u, rd)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	prep(req)
	for _, o := range opts {
		o(req)
	}
	res, err := plain.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, u, err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return result{status: res.StatusCode, header: res.Header, body: b}
}

// app is one phone talking to a BFF: version headers, its token and device, and a fresh
// Idempotency-Key on every write unless the call names one.
type app struct {
	base   string
	token  string
	device string
}

func (a *app) do(t *testing.T, method, path string, body any, opts ...opt) result {
	t.Helper()
	return send(t, method, a.base+path, body, func(r *http.Request) {
		r.Header.Set("X-Platform", "android")
		r.Header.Set("X-App-Version", "3.2.0")
		if a.token != "" {
			r.Header.Set("Authorization", "Bearer "+a.token)
		}
		if a.device != "" {
			r.Header.Set("X-Device-Id", a.device)
		}
		if method != http.MethodGet {
			r.Header.Set("Idempotency-Key", uuid.NewString())
		}
	}, opts...)
}

// offline takes the driver offline at the end of a run, ignoring the answer: it runs in a
// cleanup, where a failure must not fail the test.
func (a *app) offline() {
	req, _ := http.NewRequest(http.MethodPost, a.base+"/offline", nil)
	req.Header.Set("X-Platform", "android")
	req.Header.Set("X-App-Version", "3.2.0")
	req.Header.Set("Authorization", "Bearer "+a.token)
	req.Header.Set("X-Device-Id", a.device)
	req.Header.Set("Idempotency-Key", uuid.NewString())
	if res, err := plain.Do(req); err == nil {
		_ = res.Body.Close()
	}
}

// staff is a signed-in ops console: the session cookie and the CSRF token.
type staff struct {
	base, cookie, csrf string
}

func (s *staff) do(t *testing.T, method, path string, body any, opts ...opt) result {
	t.Helper()
	return send(t, method, s.base+path, body, func(r *http.Request) {
		r.Header.Set("Cookie", s.cookie)
		if method != http.MethodGet {
			r.Header.Set("X-CSRF-Token", s.csrf)
			r.Header.Set("Idempotency-Key", uuid.NewString())
		}
	}, opts...)
}

// signInStaff runs the OIDC code flow through devidp as login (a devidp user).
func signInStaff(t *testing.T, login string) *staff {
	t.Helper()
	const base = "http://localhost:8300/v1"
	next := base + "/auth/login?login_hint=" + url.QueryEscape(login) + "&return_to=/queue"
	var cookie string
	for hop := 0; hop < 3; hop++ {
		res := send(t, http.MethodGet, next, nil, func(*http.Request) {})
		if res.status != http.StatusFound {
			t.Fatalf("sign-in hop %d: %s", hop, res)
		}
		for _, c := range (&http.Response{Header: res.header}).Cookies() {
			if c.Name == "__Host-rh_ops" {
				cookie = c.Name + "=" + c.Value
			}
		}
		next = res.header.Get("Location")
	}
	if cookie == "" {
		t.Fatalf("no session cookie after sign-in as %s", login)
	}
	s := &staff{base: base, cookie: cookie}
	var me struct {
		CsrfToken string   `json:"csrf_token"`
		Roles     []string `json:"roles"`
	}
	s.do(t, http.MethodGet, "/me", nil).expect(t, http.StatusOK, &me)
	s.csrf = me.CsrfToken
	return s
}

// device is one app's connection to the device gateway: it holds the Subscribe stream, keeps
// every frame for await, acks must-see frames, and for a driver reports locations.
type device struct {
	client devicev1connect.DeviceServiceClient
	token  string
	cancel context.CancelFunc

	mu     sync.Mutex
	frames []*devicev1.DeviceEnvelope
	notify chan struct{}

	pos     atomic.Pointer[[2]float64]
	lastSeq atomic.Uint64 // the latest report seq the gateway acked
	mock    atomic.Bool   // marks the points mock, as a location-spoofing app would
}

// connectDevice opens the stream; the caller closes it.
func connectDevice(token string) *device {
	tr := &http.Transport{ForceAttemptHTTP2: true,
		TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, InsecureSkipVerify: true}} // local self-signed gateway
	ctx, cancel := context.WithCancel(context.Background())
	d := &device{client: devicev1connect.NewDeviceServiceClient(&http.Client{Transport: tr}, "https://localhost:9700"),
		token: token, cancel: cancel, notify: make(chan struct{}, 1)}
	go d.subscribe(ctx)
	return d
}

func (d *device) auth(h http.Header) { h.Set("Authorization", "Bearer "+d.token) }

func (d *device) subscribe(ctx context.Context) {
	var last uint64
	for ctx.Err() == nil {
		req := connect.NewRequest(&devicev1.SubscribeRequest{LastSeq: last})
		d.auth(req.Header())
		st, err := d.client.Subscribe(ctx, req)
		if err == nil {
			for st.Receive() {
				e := st.Msg()
				last = max(last, e.GetSeq())
				d.mu.Lock()
				d.frames = append(d.frames, e)
				d.mu.Unlock()
				select {
				case d.notify <- struct{}{}:
				default:
				}
				if e.GetRequiresAck() {
					a := connect.NewRequest(&devicev1.AckRequest{MsgIds: []string{e.GetMsgId()}})
					d.auth(a.Header())
					_, _ = d.client.Ack(ctx, a)
				}
			}
			_ = st.Close()
		}
		select {
		case <-ctx.Done():
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// await returns the first frame of type typ that match accepts, waiting up to limit.
func (d *device) await(t *testing.T, typ string, match func(*devicev1.DeviceEnvelope) bool, limit time.Duration) *devicev1.DeviceEnvelope {
	t.Helper()
	deadline := time.After(limit)
	for {
		d.mu.Lock()
		for _, e := range d.frames {
			if e.GetType() == typ && match(e) {
				d.mu.Unlock()
				return e
			}
		}
		seen := make([]string, 0, len(d.frames))
		for _, e := range d.frames {
			seen = append(seen, e.GetType())
		}
		d.mu.Unlock()
		select {
		case <-d.notify:
		case <-time.After(200 * time.Millisecond):
		case <-deadline:
			t.Fatalf("no %s frame within %s; frames seen: %v", typ, limit, seen)
		}
	}
}

// report sends the driver's position (moveTo changes it) at the interval the gateway asks for.
func (d *device) report(lat, lng float64) {
	d.moveTo(lat, lng)
	ctx, cancel := context.WithCancel(context.Background())
	prev := d.cancel
	d.cancel = func() { cancel(); prev() }
	go func() {
		seq := uint64(time.Now().UnixMilli())
		interval := time.Second
		var pending []*devicev1.LocationPoint
		for ctx.Err() == nil {
			seq++
			p := d.pos.Load()
			pending = append(pending, &devicev1.LocationPoint{Seq: seq, LatE7: int32(p[0] * 1e7), LngE7: int32(p[1] * 1e7),
				AccuracyM: 5, RecordedAtMs: time.Now().UnixMilli(), IsMock: d.mock.Load()})
			req := connect.NewRequest(&devicev1.ReportLocationsRequest{Points: pending})
			d.auth(req.Header())
			if res, err := d.client.ReportLocations(ctx, req); err == nil {
				acked := res.Msg.GetAckedUpToSeq()
				n := 0
				for n < len(pending) && pending[n].GetSeq() <= acked {
					n++
				}
				pending = pending[n:]
				d.lastSeq.Store(acked)
				if ms := res.Msg.GetNextIntervalMs(); ms > 0 {
					interval = time.Duration(ms) * time.Millisecond
				}
			}
			select {
			case <-ctx.Done():
			case <-time.After(min(interval, 2*time.Second)):
			}
		}
	}()
}

func (d *device) moveTo(lat, lng float64) { d.pos.Store(&[2]float64{lat, lng}) }

// awaitAcks waits until the gateway has acked n more reports.
func (d *device) awaitAcks(t *testing.T, n uint64) {
	t.Helper()
	from := d.lastSeq.Load()
	if err := eventually(context.Background(), 15*time.Second, func() error {
		if d.lastSeq.Load() < from+n {
			return fmt.Errorf("%d reports acked of %d", d.lastSeq.Load()-from, n)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func (d *device) close() { d.cancel() }

// traceparent makes a W3C traceparent with a new trace ID and returns both.
func traceparent() (header, traceID string) {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	traceID = hex.EncodeToString(b[:16])
	return "00-" + traceID + "-" + hex.EncodeToString(b[16:]) + "-01", traceID
}

// traceOf returns the trace ID of a traceparent header.
func traceOf(tp string) string {
	parts := strings.Split(tp, "-")
	if len(parts) != 4 {
		return ""
	}
	return parts[1]
}

// digits returns n random decimal digits.
func digits(n int) string {
	v, _ := rand.Int(rand.Reader, new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(n)), nil))
	return fmt.Sprintf("%0*d", n, v)
}
