package bffkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/valkey-io/valkey-go"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/h2a26/go/gen/openapi/riderapi"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/internal/valkeyx/valkeytest"
)

// fakeAuth takes the bearer token as the user ID.
type fakeAuth struct{}

func (fakeAuth) Authenticate(r *http.Request, _ Policy) (*Principal, error) {
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if tok == "" {
		return nil, NewProblem(IdentityDomain, http.StatusUnauthorized, "TOKEN_MISSING", "sign in first")
	}
	return &Principal{UserID: tok, Role: RoleRider}, nil
}

type harness struct {
	kit   *Kit
	calls atomic.Int32
	// block, when set, holds POST /v1/things until closed.
	block chan struct{}
	fail  atomic.Bool // POST /v1/things answers 503
}

func newHarness(t *testing.T, vk valkey.Client, routes Routes) *harness {
	t.Helper()
	h := &harness{}
	h.kit = New(Config{Name: "test-bff", Routes: routes, Auth: fakeAuth{}, Valkey: vk,
		MinVersions: map[string]string{"ios": "2.0.0", "android": "2.0.0"},
		Classes:     map[string]Class{"tight": {User: Limit{2, time.Minute}}, "default": {}}})
	things := func(w http.ResponseWriter, r *http.Request) {
		n := h.calls.Add(1)
		if h.block != nil {
			<-h.block
		}
		if h.fail.Load() {
			WriteProblem(w, r, NewProblem("test-bff.rh", http.StatusServiceUnavailable, "UNAVAILABLE", "x"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"n": n, "request_id": RequestID(r.Context()), "user": PrincipalFrom(r.Context()).UserID})
	}
	h.kit.Mux().Post("/v1/things", things)
	h.kit.Mux().Post("/v1/limited", things)
	h.kit.Mux().Post("/v1/finish", things)
	h.kit.Mux().Get("/v1/deadline", func(w http.ResponseWriter, r *http.Request) {
		d, ok := r.Context().Deadline()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": ok, "left_ms": time.Until(d).Milliseconds()})
	})
	h.kit.Mux().Get("/v1/sos", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	h.kit.Mux().Get("/v1/page", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	h.kit.Mux().Get("/v1/unlisted", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	return h
}

func (h *harness) do(t *testing.T, method, path, body string, hdr map[string]string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	r := httptest.NewRequest(method, path, rd)
	r.Header.Set("X-Platform", "ios")
	r.Header.Set("X-App-Version", "2.1.0")
	r.Header.Set("Content-Type", "application/json")
	for k, v := range hdr {
		if v == "" {
			r.Header.Del(k)
		} else {
			r.Header.Set(k, v)
		}
	}
	w := httptest.NewRecorder()
	h.kit.Mux().ServeHTTP(w, r)
	var m map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &m)
	return w, m
}

var testRoutes = Routes{
	"POST /v1/things":  {Mutating: true},
	"POST /v1/limited": {Mutating: true, Class: "tight"},
	"GET /v1/deadline": {Deadline: 50 * time.Millisecond},
	"GET /v1/sos":      {Safety: true, Public: true},
	"GET /v1/page":     {Public: true, Browser: true},
	"POST /v1/finish":  {Mutating: true, TripInProgress: true},
}

func TestGateRefusesRoutesWithoutPolicy(t *testing.T) {
	h := newHarness(t, nil, testRoutes)
	res, m := h.do(t, "GET", "/v1/unlisted", "", nil)
	if res.Code != 404 || m["type"] != "https://errors.test-bff.rh/NO_SUCH_ROUTE" {
		t.Fatalf("%d %v", res.Code, m)
	}
	if res.Header().Get("Content-Type") != "application/problem+json" || m["trace_id"] == nil && m["instance"] != "/v1/unlisted" {
		t.Fatalf("problem shape %v %v", res.Header(), m)
	}
}

// Every answer carries the trace it belongs to, a refusal too (ADR-0014 D2, OBS-4).
func TestAnswersCarryTheTrace(t *testing.T) {
	otel.SetTracerProvider(sdktrace.NewTracerProvider())
	otel.SetTextMapPropagator(propagation.TraceContext{})
	h := newHarness(t, nil, testRoutes)
	const trace = "4bf92f3577b34da6a3ce929d0e0e4736"
	for _, path := range []string{"/v1/sos", "/v1/unlisted"} {
		res, _ := h.do(t, "GET", path, "", map[string]string{"traceparent": "00-" + trace + "-00f067aa0ba902b7-01"})
		if got := res.Header().Get("traceresponse"); !strings.Contains(got, trace) {
			t.Errorf("%s: traceresponse %q", path, got)
		}
	}
}

func TestVersionGate(t *testing.T) {
	h := newHarness(t, nil, testRoutes)
	auth := map[string]string{"Authorization": "Bearer u1", "Idempotency-Key": "k-12345678"}
	res, m := h.do(t, "POST", "/v1/things", "{}", map[string]string{"X-App-Version": "1.9.9", "Authorization": "Bearer u1"})
	if res.Code != http.StatusUpgradeRequired || m["min_version"] != "2.0.0" {
		t.Fatalf("old app: %d %v", res.Code, m)
	}
	if res, m = h.do(t, "POST", "/v1/things", "{}", map[string]string{"X-Platform": ""}); res.Code != 400 {
		t.Fatalf("no platform: %d %v", res.Code, m)
	}
	if res, _ = h.do(t, "POST", "/v1/things", "{}", auth); res.Code != 201 {
		t.Fatalf("current app: %d", res.Code)
	}
	// Safety routes work from an outdated app.
	if res, _ = h.do(t, "GET", "/v1/sos", "", map[string]string{"X-App-Version": "0.1"}); res.Code != 204 {
		t.Fatalf("sos from an old app: %d", res.Code)
	}
	// A trip under way can be finished from an outdated app, with every other check in place.
	old := map[string]string{"X-App-Version": "1.9.9", "Authorization": "Bearer u1", "Idempotency-Key": "k-finish-1"}
	if res, m = h.do(t, "POST", "/v1/finish", "{}", old); res.Code != 201 {
		t.Fatalf("finishing a trip from an old app: %d %v", res.Code, m)
	}
	for name, drop := range map[string]struct {
		header string
		code   int
	}{"no version": {"X-App-Version", 400}, "not signed in": {"Authorization", 401}, "no key": {"Idempotency-Key", 422}} {
		hdr := map[string]string{"X-App-Version": "1.9.9", "Authorization": "Bearer u1", "Idempotency-Key": "k-finish-2"}
		hdr[drop.header] = ""
		if res, m = h.do(t, "POST", "/v1/finish", "{}", hdr); res.Code != drop.code {
			t.Fatalf("%s: %d %v", name, res.Code, m)
		}
	}
	// Browser routes (the share page) carry no app headers at all.
	if res, _ = h.do(t, "GET", "/v1/page", "", map[string]string{"X-Platform": "", "X-App-Version": ""}); res.Code != 204 {
		t.Fatalf("page from a browser: %d", res.Code)
	}
}

func TestAuthAndIdempotencyKeyRequired(t *testing.T) {
	h := newHarness(t, nil, testRoutes)
	res, m := h.do(t, "POST", "/v1/things", "{}", map[string]string{"Idempotency-Key": "k-12345678"})
	if res.Code != 401 || m["type"] != "https://errors.identity.rh/TOKEN_MISSING" {
		t.Fatalf("no token: %d %v", res.Code, m)
	}
	res, m = h.do(t, "POST", "/v1/things", "{}", map[string]string{"Authorization": "Bearer u1"})
	if res.Code != 422 || m["type"] != "https://errors.test-bff.rh/IDEMPOTENCY_KEY_REQUIRED" {
		t.Fatalf("no key: %d %v", res.Code, m)
	}
	if h.calls.Load() != 0 {
		t.Fatal("handler ran for a refused request")
	}
	// Without Valkey the key still reaches the domain as request_id.
	res, m = h.do(t, "POST", "/v1/things", "{}", map[string]string{"Authorization": "Bearer u1", "Idempotency-Key": "k-12345678"})
	if res.Code != 201 || m["request_id"] != "k-12345678" || m["user"] != "u1" {
		t.Fatalf("%d %v", res.Code, m)
	}
}

func TestDeadlineFromPolicy(t *testing.T) {
	h := newHarness(t, nil, testRoutes)
	_, m := h.do(t, "GET", "/v1/deadline", "", map[string]string{"Authorization": "Bearer u1"})
	if m["ok"] != true || m["left_ms"].(float64) > 50 {
		t.Fatalf("deadline %v", m)
	}
}

func TestIdempotentReplay(t *testing.T) {
	vk := valkeytest.Client(t)
	h := newHarness(t, vk, testRoutes)
	user := "u-" + uuid.NewString()
	key := "k-" + uuid.NewString()[:12]
	hdr := map[string]string{"Authorization": "Bearer " + user, "Idempotency-Key": key}
	res1, m1 := h.do(t, "POST", "/v1/things", `{"a":1}`, hdr)
	res2, m2 := h.do(t, "POST", "/v1/things", `{"a":1}`, hdr)
	if res1.Code != 201 || res2.Code != 201 || m1["n"] != m2["n"] || h.calls.Load() != 1 {
		t.Fatalf("replay: %d %v / %d %v (calls %d)", res1.Code, m1, res2.Code, m2, h.calls.Load())
	}
	if res2.Header().Get("Idempotent-Replayed") != "true" || res1.Header().Get("Idempotent-Replayed") != "" {
		t.Fatal("replay header")
	}
	if res, m := h.do(t, "POST", "/v1/things", `{"a":2}`, hdr); res.Code != 422 || m["type"] != "https://errors.test-bff.rh/IDEMPOTENCY_KEY_REUSED" {
		t.Fatalf("other body: %d %v", res.Code, m)
	}
	// Keys are per user: another user's same key is a new request.
	if res, _ := h.do(t, "POST", "/v1/things", `{"a":1}`, map[string]string{"Authorization": "Bearer other-" + user, "Idempotency-Key": key}); res.Code != 201 || h.calls.Load() != 2 {
		t.Fatal("key shared across users")
	}
}

func TestIdempotencyInFlightAndFailures(t *testing.T) {
	vk := valkeytest.Client(t)
	h := newHarness(t, vk, testRoutes)
	hdr := map[string]string{"Authorization": "Bearer u-" + uuid.NewString(), "Idempotency-Key": "k-" + uuid.NewString()[:12]}
	h.block = make(chan struct{})
	done := make(chan int)
	go func() { res, _ := h.do(t, "POST", "/v1/things", `{}`, hdr); done <- res.Code }()
	for h.calls.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	res, m := h.do(t, "POST", "/v1/things", `{}`, hdr)
	if res.Code != 409 || res.Header().Get("Retry-After") != "1" || m["type"] != "https://errors.test-bff.rh/REQUEST_IN_PROGRESS" {
		t.Fatalf("in flight: %d %v", res.Code, m)
	}
	close(h.block)
	if s := <-done; s != 201 {
		t.Fatalf("first: %d", s)
	}
	h.block = nil
	// A 5xx is not kept: the retry runs again.
	hdr["Idempotency-Key"] = "k-" + uuid.NewString()[:12]
	h.fail.Store(true)
	if res, _ := h.do(t, "POST", "/v1/things", `{}`, hdr); res.Code != 503 {
		t.Fatal("want 503")
	}
	h.fail.Store(false)
	before := h.calls.Load()
	if res, _ := h.do(t, "POST", "/v1/things", `{}`, hdr); res.Code != 201 || h.calls.Load() != before+1 {
		t.Fatal("retry after 5xx did not run")
	}
}

func TestRateLimit(t *testing.T) {
	vk := valkeytest.Client(t)
	h := newHarness(t, vk, testRoutes)
	user := "u-" + uuid.NewString()
	for i := range 3 {
		res, m := h.do(t, "POST", "/v1/limited", `{}`, map[string]string{"Authorization": "Bearer " + user, "Idempotency-Key": fmt.Sprintf("k-%d-%s", i, user[:8])})
		if i < 2 && res.Code != 201 {
			t.Fatalf("request %d: %d %v", i, res.Code, m)
		}
		if i == 2 && (res.Code != 429 || res.Header().Get("Retry-After") == "" || m["type"] != "https://errors.test-bff.rh/RATE_LIMITED") {
			t.Fatalf("third: %d %v", res.Code, m)
		}
	}
	// Valkey gone: fail open.
	dead, err := valkey.NewClient(valkey.ClientOption{InitAddress: []string{os.Getenv("TEST_VALKEY_ADDR")}})
	if err != nil {
		t.Skip(err)
	}
	dead.Close()
	h2 := newHarness(t, dead, testRoutes)
	res, _ := h2.do(t, "POST", "/v1/limited", `{}`, map[string]string{"Authorization": "Bearer " + user, "Idempotency-Key": "k-" + uuid.NewString()[:12]})
	if res.Code != 201 {
		t.Fatalf("valkey down: %d", res.Code)
	}
}

func TestValidationAgainstSpec(t *testing.T) {
	spec, err := riderapi.GetSpec()
	if err != nil {
		t.Fatal(err)
	}
	k := New(Config{Name: "rider-bff", Spec: spec, Auth: fakeAuth{}, Routes: Routes{"POST /v1/quotes": {Mutating: true}}})
	k.Mux().Post("/v1/quotes", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
	h := &harness{kit: k}
	res, m := h.do(t, "POST", "/v1/quotes", `{"pickup":{"lat":"x","lng":1},"dropoff":{"lat":1,"lng":2,"z":1},"tiers":["Boat!"]}`,
		map[string]string{"Authorization": "Bearer u1", "Idempotency-Key": "k-12345678"})
	if res.Code != 422 {
		t.Fatalf("%d %v", res.Code, m)
	}
	fields := map[string]bool{}
	for _, e := range m["errors"].([]any) {
		fields[e.(map[string]any)["field"].(string)] = true
	}
	for _, f := range []string{"body:/pickup/lat", "body:/dropoff", "body:/tiers/0"} {
		if !fields[f] {
			t.Errorf("missing field error %s in %v", f, fields)
		}
	}
	res, _ = h.do(t, "POST", "/v1/quotes", `{"pickup":{"lat":3.1,"lng":101.6},"dropoff":{"lat":3.2,"lng":101.7}}`,
		map[string]string{"Authorization": "Bearer u1", "Idempotency-Key": "k-12345678"})
	if res.Code != 200 {
		t.Fatalf("valid body refused: %d", res.Code)
	}
}

// format: uuid is checked (kin-openapi skips it unless the format is defined).
func TestValidationChecksUUIDs(t *testing.T) {
	spec, err := riderapi.GetSpec()
	if err != nil {
		t.Fatal(err)
	}
	k := New(Config{Name: "rider-bff", Spec: spec, Auth: fakeAuth{}, Routes: Routes{"GET /v1/trips/{tripId}": {}}})
	k.Mux().Get("/v1/trips/{tripId}", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
	h := &harness{kit: k}
	res, m := h.do(t, "GET", "/v1/trips/SAF-77", "", map[string]string{"Authorization": "Bearer u1"})
	if res.Code != 422 {
		t.Fatalf("non-UUID trip id: %d %v", res.Code, m)
	}
	res, _ = h.do(t, "GET", "/v1/trips/"+uuid.NewString(), "", map[string]string{"Authorization": "Bearer u1"})
	if res.Code != 200 {
		t.Fatalf("UUID trip id refused: %d", res.Code)
	}
}

func TestProblemFrom(t *testing.T) {
	st, _ := status.New(codes.NotFound, "trip not found").WithDetails(&errdetails.ErrorInfo{Reason: "TRIP_NOT_FOUND", Domain: "trip.rh"})
	cases := []struct {
		err         error
		status      int
		typ, detail string
		retry       int
	}{
		{grpcx.FromStatus(st.Err()), 404, "https://errors.trip.rh/TRIP_NOT_FOUND", "trip not found", 0},
		{grpcx.FromStatus(status.Error(codes.Unavailable, "dial tcp 10.0.0.1:9100")), 503, "https://errors.rider-bff.rh/UNAVAILABLE", "temporarily unavailable; retry", 1},
		{grpcx.FromStatus(context.DeadlineExceeded), 503, "https://errors.rider-bff.rh/UNAVAILABLE", "temporarily unavailable; retry", 1},
		{apperr.New(apperr.FailedPrecondition, "OFFER_EXPIRED", "too late"), 409, "https://errors.rider-bff.rh/OFFER_EXPIRED", "too late", 0},
		{errors.New("boom: secret detail"), 500, "https://errors.rider-bff.rh/INTERNAL", "internal error", 0},
		{NewProblem("x.rh", 429, "RATE_LIMITED", "slow down"), 429, "https://errors.x.rh/RATE_LIMITED", "slow down", 0},
	}
	for _, c := range cases {
		p := ProblemFrom("rider-bff.rh", c.err)
		if p.Status != c.status || p.Type != c.typ || p.Detail != c.detail || p.retryAfter != c.retry {
			t.Errorf("%v → %d %s %q %d", c.err, p.Status, p.Type, p.Detail, p.retryAfter)
		}
	}
}

func TestOlderThan(t *testing.T) {
	for _, c := range []struct {
		v, min string
		old    bool
	}{{"2.0.0", "2.0.0", false}, {"2.0", "2.0.1", true}, {"10.0.0", "9.9.9", false}, {"v3", "2.9", false}, {"junk", "1.0", true}, {"1.0", "", false}} {
		if got := olderThan(c.v, c.min); got != c.old {
			t.Errorf("olderThan(%q, %q) = %v", c.v, c.min, got)
		}
	}
}

func TestPhoneRateKey(t *testing.T) {
	if PhoneRateKey([]byte(`{"phone":"+60 12-345 6789"}`)) != "60123456789" || PhoneRateKey([]byte(`nope`)) != "" {
		t.Fatal("phone key")
	}
}
