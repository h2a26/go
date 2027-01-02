package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/h2a26/go/gen/openapi/riderapi"
	commonv1 "github.com/h2a26/go/gen/rh/common/v1"
	supplyv1 "github.com/h2a26/go/gen/rh/driversupply/v1"
	locationv1 "github.com/h2a26/go/gen/rh/location/v1"
	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/bffkit"
	"github.com/h2a26/go/internal/grpcx"
)

// headerAuth takes the bearer token as the rider ID.
type headerAuth struct{}

func (headerAuth) Authenticate(r *http.Request, _ bffkit.Policy) (*bffkit.Principal, error) {
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if tok == "" {
		return nil, bffkit.NewProblem(bffkit.IdentityDomain, 401, "TOKEN_MISSING", "")
	}
	return &bffkit.Principal{UserID: tok, Role: bffkit.RoleRider}, nil
}

type fakeTrip struct {
	tripv1.TripServiceClient
	create   *tripv1.CreateTripRequest
	trip     *tripv1.Trip
	canceled *tripv1.CancelTripRequest
	cancel   error
	asked    *tripv1.GetLiveRouteRequest
	route    *tripv1.LiveRoute
}

func (f *fakeTrip) ListRiderTrips(_ context.Context, r *tripv1.ListRiderTripsRequest, _ ...grpc.CallOption) (*tripv1.ListRiderTripsResponse, error) {
	if r.GetBeforeTripId() != "" {
		return &tripv1.ListRiderTripsResponse{}, nil
	}
	return &tripv1.ListRiderTripsResponse{NextBefore: "0b6f3c1e-2a4d-4f8e-9c7a-5d1e2f3a4b5c", Trips: []*tripv1.PastTrip{
		{TripId: r.GetRiderId() + "-1", State: "COMPLETED", FinalFareSen: 1260, DropoffPlace: &tripv1.Place{Name: "The Sphere", DistanceM: 80}},
		{TripId: r.GetRiderId() + "-2", State: "NO_SHOW", CancelFeeSen: 500}}}, nil
}

func (f *fakeTrip) GetLiveRoute(_ context.Context, r *tripv1.GetLiveRouteRequest, _ ...grpc.CallOption) (*tripv1.GetLiveRouteResponse, error) {
	f.asked = r
	return &tripv1.GetLiveRouteResponse{Route: f.route}, nil
}

func (f *fakeTrip) CreateTrip(_ context.Context, r *tripv1.CreateTripRequest, _ ...grpc.CallOption) (*tripv1.CreateTripResponse, error) {
	f.create = r
	return &tripv1.CreateTripResponse{TripId: "11111111-1111-1111-1111-111111111111", State: "SEARCHING", Code: "AB12CD34"}, nil
}

func (f *fakeTrip) GetTrip(context.Context, *tripv1.GetTripRequest, ...grpc.CallOption) (*tripv1.GetTripResponse, error) {
	return &tripv1.GetTripResponse{Trip: f.trip}, nil
}

func (f *fakeTrip) CancelPreview(context.Context, *tripv1.CancelPreviewRequest, ...grpc.CallOption) (*tripv1.CancelPreviewResponse, error) {
	return &tripv1.CancelPreviewResponse{FeeSen: 500, FreeReasons: []string{"DRIVER_ASKED"}}, nil
}

func (f *fakeTrip) CancelTrip(_ context.Context, r *tripv1.CancelTripRequest, _ ...grpc.CallOption) (*tripv1.CancelTripResponse, error) {
	f.canceled = r
	return &tripv1.CancelTripResponse{FeeSen: 500}, f.cancel
}

type fakeSupply struct {
	supplyv1.DriverSupplyServiceClient
	fail bool
}

func (f *fakeSupply) GetDriverCard(context.Context, *supplyv1.GetDriverCardRequest, ...grpc.CallOption) (*supplyv1.GetDriverCardResponse, error) {
	if f.fail {
		return nil, grpcx.FromStatus(status.Error(codes.Unavailable, "down"))
	}
	return &supplyv1.GetDriverCardResponse{DisplayName: "Aminah", Plate: "WXY 1234", Make: "Perodua"}, nil
}

type fakePricing struct {
	pricingv1.PricingServiceClient
	req      *pricingv1.CreateQuotesRequest
	degraded bool
}

func (f *fakePricing) CreateQuotes(_ context.Context, r *pricingv1.CreateQuotesRequest, _ ...grpc.CallOption) (*pricingv1.CreateQuotesResponse, error) {
	f.req = r
	return &pricingv1.CreateQuotesResponse{Offers: []*pricingv1.QuoteOffer{{Quote: &pricingv1.Quote{QuoteId: "q1", Tier: "car",
		TotalMinor: 1850, SurgeMultiplier: 1, ExpiresAtMs: 99, Route: &pricingv1.RouteSummary{DistanceM: 5200, DurationS: 900, Polyline: "abc", Degraded: f.degraded}},
		SignedQuote: []byte{1, 2, 3}}}}, nil
}

type fakeLocation struct {
	locationv1.LocationServiceClient
	calls atomic.Int32
}

func (f *fakeLocation) GetViewport(context.Context, *locationv1.GetViewportRequest, ...grpc.CallOption) (*locationv1.GetViewportResponse, error) {
	f.calls.Add(1)
	return &locationv1.GetViewportResponse{Viewport: &locationv1.Viewport{BuiltAtMs: 7,
		Vehicles: []*locationv1.VehicleMarker{{Position: &commonv1.LatLng{LatE7: 31390000, LngE7: 1016869000}, HeadingDeg: 90}}}}, nil
}

type fakePayments struct {
	paymentsv1.PaymentsServiceClient
	asked string
}

func (f *fakePayments) ListMethods(_ context.Context, r *paymentsv1.ListMethodsRequest, _ ...grpc.CallOption) (*paymentsv1.ListMethodsResponse, error) {
	f.asked = r.GetOwnerId()
	return &paymentsv1.ListMethodsResponse{Methods: []*paymentsv1.PaymentMethod{{MethodId: "0b6f3c1e-2a4d-4f8e-9c7a-5d1e2f3a4b5c",
		Kind: "CARD", Brand: "visa", Last4: "1111", IsDefault: true}}}, nil
}

func (f *fakePayments) SetDefault(_ context.Context, r *paymentsv1.SetDefaultRequest, _ ...grpc.CallOption) (*paymentsv1.SetDefaultResponse, error) {
	f.asked = r.GetOwnerId() + " " + r.GetMethodId()
	return &paymentsv1.SetDefaultResponse{}, nil
}

func (f *fakePayments) GetTripPayment(_ context.Context, r *paymentsv1.GetTripPaymentRequest, _ ...grpc.CallOption) (*paymentsv1.GetTripPaymentResponse, error) {
	return &paymentsv1.GetTripPaymentResponse{TripId: r.GetTripId(), Status: "PAID",
		Charges: []*paymentsv1.Charge{{ChargeId: "c1", Purpose: "TRIP", State: "CAPTURED", CapturedMinor: 1860}}}, nil
}

type env struct {
	h        http.Handler
	payments *fakePayments
	trip     *fakeTrip
	supply   *fakeSupply
	pricing  *fakePricing
	location *fakeLocation
	maps     *fakeMaps
}

func newEnv(t *testing.T) *env {
	t.Helper()
	spec, err := riderapi.GetSpec()
	if err != nil {
		t.Fatal(err)
	}
	e := &env{trip: &fakeTrip{}, supply: &fakeSupply{}, pricing: &fakePricing{}, location: &fakeLocation{}, payments: &fakePayments{}, maps: &fakeMaps{}}
	kit := bffkit.New(bffkit.Config{Name: "rider-bff", Spec: spec, Routes: Routes(), Auth: headerAuth{}})
	e.h = Handler(kit, New(Clients{Trip: e.trip, Supply: e.supply, Pricing: e.pricing, Location: e.location,
		Payments: e.payments, Maps: e.maps, Identity: &fakeIdentity{}}, bffkit.DevAttestor{}))
	return e
}

func (e *env) do(t *testing.T, method, path, user, body string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	r := httptest.NewRequest(method, path, rd)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Idempotency-Key", "key-0000001")
	if user != "" {
		r.Header.Set("Authorization", "Bearer "+user)
	}
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	var m map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &m)
	return w, m
}

func TestEveryOperationHasAPolicy(t *testing.T) {
	spec, _ := riderapi.GetSpec()
	if bad := bffkit.CheckRoutes(spec, Routes()); len(bad) > 0 {
		t.Fatal(bad)
	}
}

func TestBookTakesRiderFromTokenAndKeyAsRequestID(t *testing.T) {
	e := newEnv(t)
	res, m := e.do(t, "POST", "/v1/trips", "r1", `{"quote_id":"q1","payment_method_id":"CASH","signed_quote":"AQID"}`)
	if res.Code != 201 || m["code"] != "AB12CD34" {
		t.Fatalf("%d %v", res.Code, m)
	}
	c := e.trip.create
	if c.GetRiderId() != "r1" || c.GetRequestId() != "key-0000001" || string(c.GetSignedQuote()) != "\x01\x02\x03" {
		t.Fatalf("create %v", c)
	}
}

func TestQuotesConvertDegrees(t *testing.T) {
	e := newEnv(t)
	res, m := e.do(t, "POST", "/v1/quotes", "r1", `{"pickup":{"lat":3.139,"lng":101.6869},"dropoff":{"lat":3.1579,"lng":101.7116},"tiers":["car"]}`)
	if res.Code != 200 {
		t.Fatalf("%d %v", res.Code, m)
	}
	q := e.pricing.req
	if q.GetRiderId() != "r1" || q.GetPickup().GetLatE7() != 31390000 || q.GetDropoff().GetLngE7() != 1017116000 || q.GetTiers()[0] != "car" {
		t.Fatalf("quote request %v", q)
	}
	offer := m["offers"].([]any)[0].(map[string]any)
	if offer["total_minor"] != 1850.0 || offer["distance_m"] != 5200.0 || offer["signed_quote"] != "AQID" {
		t.Fatalf("offer %v", offer)
	}
	if m["route_polyline"] != "abc" {
		t.Fatalf("route %v", m["route_polyline"])
	}
}

// A degraded route is a straight line across the city: the app must not draw it as a road.
func TestQuotesLeaveOutADegradedRoute(t *testing.T) {
	e := newEnv(t)
	e.pricing.degraded = true
	res, m := e.do(t, "POST", "/v1/quotes", "r1", `{"pickup":{"lat":3.139,"lng":101.6869},"dropoff":{"lat":3.1579,"lng":101.7116}}`)
	if _, ok := m["route_polyline"]; res.Code != 200 || ok || len(m["offers"].([]any)) != 1 {
		t.Fatalf("%d %v", res.Code, m)
	}
}

// The road ahead is asked for as the token's rider; no route is an empty object.
func TestTripRoute(t *testing.T) {
	e := newEnv(t)
	const path = "/v1/trips/11111111-1111-1111-1111-111111111111/route"
	if res, m := e.do(t, "GET", path, "r1", ""); res.Code != 200 || len(m) != 0 || e.trip.asked.GetUserId() != "r1" {
		t.Fatalf("no route: %d %v", res.Code, m)
	}
	e.trip.route = &tripv1.LiveRoute{Leg: "TO_DROPOFF", Polyline: "abc", DistanceM: 900, DurationS: 135, PositionAtMs: 7,
		Traffic: []*tripv1.RouteTraffic{{FromIndex: 0, ToIndex: 4, Level: "HEAVY", DelayS: 360, RoadName: "Jalan Syed Putra"}}}
	res, m := e.do(t, "GET", path, "r1", "")
	r, _ := m["route"].(map[string]any)
	if res.Code != 200 || r["leg"] != "TO_DROPOFF" || r["distance_m"] != 900.0 || r["position_at_ms"] != 7.0 {
		t.Fatalf("%d %v", res.Code, m)
	}
	tr := r["traffic"].([]any)[0].(map[string]any)
	if tr["from_index"] != 0.0 || tr["to_index"] != 4.0 || tr["level"] != "HEAVY" || tr["delay_s"] != 360.0 || tr["road_name"] != "Jalan Syed Putra" {
		t.Fatalf("traffic %v", tr)
	}
}

func TestTripViewIsTheRidersOwn(t *testing.T) {
	e := newEnv(t)
	e.trip.trip = &tripv1.Trip{TripId: "11111111-1111-1111-1111-111111111111", RiderId: "r2", DriverId: "d1", State: "DRIVER_ASSIGNED",
		Pickup: &commonv1.LatLng{LatE7: 31390000, LngE7: 1016869000}}
	res, m := e.do(t, "GET", "/v1/trips/11111111-1111-1111-1111-111111111111", "r1", "")
	if res.Code != 404 || m["type"] != "https://errors.trip.rh/TRIP_NOT_FOUND" {
		t.Fatalf("another rider's trip: %d %v", res.Code, m)
	}
	e.trip.trip.RiderId = "r1"
	res, m = e.do(t, "GET", "/v1/trips/11111111-1111-1111-1111-111111111111", "r1", "")
	if res.Code != 200 || m["driver"].(map[string]any)["plate"] != "WXY 1234" || m["pickup"].(map[string]any)["lat"] != 3.139 {
		t.Fatalf("own trip: %d %v", res.Code, m)
	}
	e.supply.fail = true // the card is optional
	if res, m = e.do(t, "GET", "/v1/trips/11111111-1111-1111-1111-111111111111", "r1", ""); res.Code != 200 || m["driver"] != nil {
		t.Fatalf("without the card: %d %v", res.Code, m)
	}
}

// The rider sees the clock and its price, not when the driver may leave (trip TSD §5.8).
func TestWaitingClock(t *testing.T) {
	e := newEnv(t)
	e.trip.trip = &tripv1.Trip{TripId: "11111111-1111-1111-1111-111111111111", RiderId: "r1", State: "DRIVER_ARRIVED",
		Waiting: &tripv1.Waiting{StartedAtMs: 1000, PaidFromMs: 181000, NoShowFromMs: 301000, PerMinuteSen: 30}}
	res, m := e.do(t, "GET", "/v1/trips/11111111-1111-1111-1111-111111111111", "r1", "")
	w, _ := m["waiting"].(map[string]any)
	if res.Code != 200 || len(w) != 3 || w["started_at_ms"] != 1000.0 || w["paid_from_ms"] != 181000.0 || w["per_minute_minor"] != 30.0 {
		t.Fatalf("%d %v", res.Code, w)
	}
	e.trip.trip.Waiting.PerMinuteSen = 0
	_, m = e.do(t, "GET", "/v1/trips/11111111-1111-1111-1111-111111111111", "r1", "")
	if w, _ = m["waiting"].(map[string]any); len(w) != 2 {
		t.Fatalf("a price nobody knows: %v", w)
	}
}

// What the two points are called, as the driver reads it too (trip TSD §5.9).
func TestTripPlaceNames(t *testing.T) {
	e := newEnv(t)
	e.trip.trip = &tripv1.Trip{TripId: "11111111-1111-1111-1111-111111111111", RiderId: "r1", State: "SEARCHING",
		DropoffPlace: &tripv1.Place{Name: "The Sphere", Area: "Bangsar South"}}
	_, m := e.do(t, "GET", "/v1/trips/11111111-1111-1111-1111-111111111111", "r1", "")
	if p, _ := m["dropoff_place"].(map[string]any); len(p) != 2 || p["name"] != "The Sphere" || p["area"] != "Bangsar South" || m["pickup_place"] != nil {
		t.Fatalf("%v", m)
	}
}

// The preview names what is free, and the fee the rider saw goes to trip, 0 included.
func TestCancelWithTheShownFee(t *testing.T) {
	e := newEnv(t)
	const path = "/v1/trips/11111111-1111-1111-1111-111111111111/cancel"
	_, m := e.do(t, "GET", path+"-preview", "r1", "")
	if f, _ := m["free_reasons"].([]any); m["fee_minor"] != 500.0 || len(f) != 1 || f[0] != "DRIVER_ASKED" {
		t.Fatalf("preview %v", m)
	}
	if e.do(t, "POST", path, "r1", `{"reason":"OTHER"}`); e.trip.canceled.ShownFeeSen != nil {
		t.Fatalf("an app that shows nothing: %v", e.trip.canceled)
	}
	e.do(t, "POST", path, "r1", `{"reason":"DRIVER_ASKED","shown_fee_minor":0}`)
	if c := e.trip.canceled; c.GetReason() != "DRIVER_ASKED" || c.ShownFeeSen == nil || *c.ShownFeeSen != 0 {
		t.Fatalf("%v", c)
	}
}

func TestDomainErrorsKeepTheirType(t *testing.T) {
	e := newEnv(t)
	st, _ := status.New(codes.FailedPrecondition, "trip is on the way").WithDetails(&errdetails.ErrorInfo{Reason: "ILLEGAL_TRANSITION", Domain: "trip.rh"})
	e.trip.cancel = grpcx.FromStatus(st.Err())
	res, m := e.do(t, "POST", "/v1/trips/11111111-1111-1111-1111-111111111111/cancel", "r1", `{"reason":"CHANGED_MIND"}`)
	if res.Code != 409 || m["type"] != "https://errors.trip.rh/ILLEGAL_TRANSITION" || m["detail"] != "trip is on the way" {
		t.Fatalf("%d %v", res.Code, m)
	}
	e.trip.cancel = grpcx.FromStatus(errors.New("unexpected"))
	if res, m = e.do(t, "POST", "/v1/trips/11111111-1111-1111-1111-111111111111/cancel", "r1", `{"reason":"CHANGED_MIND"}`); res.Code != 500 || m["detail"] != "internal error" {
		t.Fatalf("internal: %d %v", res.Code, m)
	}
}

func TestNearbyVehiclesCachedPerCellAndTier(t *testing.T) {
	e := newEnv(t)
	for range 3 {
		res, m := e.do(t, "GET", "/v1/nearby-vehicles?cell=88658f4a4bfffff&tier=car", "", "")
		if res.Code != 200 || res.Header().Get("Cache-Control") != "public, max-age=3" || len(m["vehicles"].([]any)) != 1 {
			t.Fatalf("%d %v %v", res.Code, res.Header(), m)
		}
	}
	e.do(t, "GET", "/v1/nearby-vehicles?cell=88658f4a4bfffff&tier=bike", "", "")
	if n := e.location.calls.Load(); n != 2 {
		t.Fatalf("location called %d times", n)
	}
}

// A card booking must name one of the rider's own saved cards.
func TestBookOnlyWithTheRidersCard(t *testing.T) {
	e := newEnv(t)
	res, m := e.do(t, "POST", "/v1/trips", "r1", `{"quote_id":"q1","payment_method_id":"someone-elses","signed_quote":"AQID"}`)
	if res.Code != 422 || m["type"] != "https://errors.payments.rh/PAYMENT_METHOD_NOT_FOUND" || e.trip.create != nil {
		t.Fatalf("%d %v", res.Code, m)
	}
	res, _ = e.do(t, "POST", "/v1/trips", "r1", `{"quote_id":"q1","payment_method_id":"0b6f3c1e-2a4d-4f8e-9c7a-5d1e2f3a4b5c","signed_quote":"AQID"}`)
	if res.Code != 201 || e.payments.asked != "r1" {
		t.Fatalf("own card: %d", res.Code)
	}
}

func TestTripPaymentIsTheRidersOwn(t *testing.T) {
	e := newEnv(t)
	e.trip.trip = &tripv1.Trip{TripId: "11111111-1111-1111-1111-111111111111", RiderId: "r2"}
	if res, m := e.do(t, "GET", "/v1/trips/11111111-1111-1111-1111-111111111111/payment", "r1", ""); res.Code != 404 {
		t.Fatalf("another rider's payment: %d %v", res.Code, m)
	}
	e.trip.trip.RiderId = "r1"
	res, m := e.do(t, "GET", "/v1/trips/11111111-1111-1111-1111-111111111111/payment", "r1", "")
	if res.Code != 200 || m["status"] != "PAID" || len(m["charges"].([]any)) != 1 {
		t.Fatalf("%d %v", res.Code, m)
	}
}

func (f *fakePayments) ListRefunds(_ context.Context, r *paymentsv1.ListRefundsRequest, _ ...grpc.CallOption) (*paymentsv1.ListRefundsResponse, error) {
	return &paymentsv1.ListRefundsResponse{Refunds: []*paymentsv1.Refund{
		{RefundId: "f1", TripId: r.GetTripId(), State: "PAID", AmountMinor: 300, Destination: "VOUCHER"},
		{RefundId: "f2", TripId: r.GetTripId(), State: "REQUESTED", AmountMinor: 200}}}, nil
}

// PAY-FR-09: the receipt is the rider's own completed trip's fare lines, payment state and
// refunds; discounts are negative lines and empty lines are left out.
func TestReceipt(t *testing.T) {
	e := newEnv(t)
	const path = "/v1/trips/11111111-1111-1111-1111-111111111111/receipt"
	e.trip.trip = &tripv1.Trip{TripId: "11111111-1111-1111-1111-111111111111", RiderId: "r1", State: "IN_PROGRESS"}
	if res, m := e.do(t, "GET", path, "r1", ""); res.Code == 200 {
		t.Fatalf("a receipt before completion: %v", m)
	}
	e.trip.trip = &tripv1.Trip{TripId: "11111111-1111-1111-1111-111111111111", RiderId: "r2", State: "COMPLETED",
		PaymentMethod: "pm-1", CompletedAtMs: 1_765_000_000_000,
		FinalBreakdown: &pricingv1.FareBreakdown{RiderTotalMinor: 1660, Rider: &pricingv1.FareLines{BaseMinor: 300,
			DistanceMinor: 1050, TimeMinor: 450, WaitingMinor: 60, PromoMinor: 200, CarriedMinor: 500, VoucherMinor: 500}}}
	if res, _ := e.do(t, "GET", path, "r1", ""); res.Code != 404 {
		t.Fatalf("another rider's receipt: %d", res.Code)
	}
	e.trip.trip.RiderId = "r1"
	res, m := e.do(t, "GET", path, "r1", "")
	if res.Code != 200 || m["payment_method"] != "CARD" || m["total_minor"] != 1660.0 || m["payment_status"] != "PAID" ||
		m["refunded_minor"] != 300.0 || len(m["refunds"].([]any)) != 2 {
		t.Fatalf("%d %v", res.Code, m)
	}
	var lines []string
	sum := 0.0
	for _, l := range m["lines"].([]any) {
		x := l.(map[string]any)
		lines = append(lines, x["code"].(string))
		sum += x["amount_minor"].(float64)
	}
	if strings.Join(lines, ",") != "FARE,WAITING,PROMO,CARRIED_FEES,VOUCHER" || sum != 1660 {
		t.Fatalf("lines %v sum %v", lines, sum)
	}
}

// What an app below the minimum version may still call: enough to finish a trip, never to
// begin one (ADR-0006). A route added here needs that reason.
func TestOutdatedAppRoutes(t *testing.T) {
	want := []string{
		"GET /v1/trips/active",
		"GET /v1/trips/{tripId}",
		"GET /v1/trips/{tripId}/cancel-preview",
		"GET /v1/trips/{tripId}/payment",
		"GET /v1/trips/{tripId}/receipt",
		"GET /v1/trips/{tripId}/route",
		"POST /v1/auth/logout",
		"POST /v1/auth/refresh",
		"POST /v1/trips/{tripId}/cancel",
	}
	var got []string
	for route, p := range Routes() {
		if p.TripInProgress {
			got = append(got, route)
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("routes open to an outdated app:\n got %v\nwant %v", got, want)
	}
}
