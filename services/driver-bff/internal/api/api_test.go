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
	"testing"
	"time"

	"google.golang.org/grpc"

	"github.com/h2a26/go/gen/openapi/driverapi"
	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
	dispatchv1 "github.com/h2a26/go/gen/rh/dispatch/v1"
	supplyv1 "github.com/h2a26/go/gen/rh/driversupply/v1"
	identityv1 "github.com/h2a26/go/gen/rh/identity/v1"
	mapsv1 "github.com/h2a26/go/gen/rh/maps/v1"
	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/bffkit"
)

// headerAuth applies the dev_ok policy like TokenAuth: the token is "<driver>[,unconfirmed][,city]".
type headerAuth struct{}

func (headerAuth) Authenticate(r *http.Request, pol bffkit.Policy) (*bffkit.Principal, error) {
	parts := strings.Split(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), ",")
	p := &bffkit.Principal{UserID: parts[0], Role: bffkit.RoleDriver, DevOK: true, DeviceID: "dev1"}
	for _, x := range parts[1:] {
		if x == "unconfirmed" {
			p.DevOK = false
		} else {
			p.City = x
		}
	}
	if !p.DevOK && !pol.AllowUnconfirmedDevice {
		return nil, bffkit.NewProblem(bffkit.IdentityDomain, 403, "DEVICE_NOT_CONFIRMED", "")
	}
	return p, nil
}

type fakeDispatch struct {
	dispatchv1.DispatchServiceClient
	accept   *dispatchv1.AcceptOfferRequest
	deadline time.Duration
}

func (f *fakeDispatch) AcceptOffer(ctx context.Context, r *dispatchv1.AcceptOfferRequest, _ ...grpc.CallOption) (*dispatchv1.AcceptOfferResponse, error) {
	f.accept = r
	d, _ := ctx.Deadline()
	f.deadline = time.Until(d)
	return &dispatchv1.AcceptOfferResponse{TripId: "t1"}, nil
}

func (f *fakeDispatch) GetActiveOffer(context.Context, *dispatchv1.GetActiveOfferRequest, ...grpc.CallOption) (*dispatchv1.GetActiveOfferResponse, error) {
	return &dispatchv1.GetActiveOfferResponse{RemainingMs: 9000, State: "DELIVERED", Offer: &devicev1.OfferCreated{OfferId: "o1", TripId: "t1",
		PickupLatE7: 31390000, PickupLngE7: 1016869000, EstEarningsSen: 1500, CountdownS: 15, Tier: "car", SurgeMultiplier: 1}}, nil
}

type fakeSupply struct {
	supplyv1.DriverSupplyServiceClient
	online, driverReads int
}

func (f *fakeSupply) GetDriver(_ context.Context, r *supplyv1.GetDriverRequest, _ ...grpc.CallOption) (*supplyv1.GetDriverResponse, error) {
	f.driverReads++
	return &supplyv1.GetDriverResponse{Driver: &supplyv1.Driver{DriverId: r.GetDriverId(), Status: "ACTIVE", City: "PEN"}}, nil
}

func (f *fakeSupply) GoOnline(context.Context, *supplyv1.GoOnlineRequest, ...grpc.CallOption) (*supplyv1.GoOnlineResponse, error) {
	f.online++
	return &supplyv1.GoOnlineResponse{Status: "ONLINE"}, nil
}

type fakePricing struct {
	pricingv1.PricingServiceClient
	city string
}

func (f *fakePricing) GetSurgeMap(_ context.Context, r *pricingv1.GetSurgeMapRequest, _ ...grpc.CallOption) (*pricingv1.GetSurgeMapResponse, error) {
	f.city = r.GetCity()
	return &pricingv1.GetSurgeMapResponse{Version: "v1", Cells: []*pricingv1.SurgeCell{{Cell: "8765", Multiplier: 1.4}}}, nil
}

type fakeIdentity struct {
	identityv1.IdentityServiceClient
	start   *identityv1.StartOtpRequest
	refresh *identityv1.RefreshRequest
	asked   string // the rider whose name was asked for
	name    string
	err     error
}

func (f *fakeIdentity) GetRiderName(_ context.Context, r *identityv1.GetRiderNameRequest, _ ...grpc.CallOption) (*identityv1.GetRiderNameResponse, error) {
	f.asked = r.GetRiderId()
	if f.err != nil {
		return nil, f.err
	}
	return &identityv1.GetRiderNameResponse{Name: f.name}, nil
}

func (f *fakeIdentity) StartOtp(_ context.Context, r *identityv1.StartOtpRequest, _ ...grpc.CallOption) (*identityv1.StartOtpResponse, error) {
	f.start = r
	return &identityv1.StartOtpResponse{ChallengeId: "c1"}, nil
}

func (f *fakeIdentity) Refresh(_ context.Context, r *identityv1.RefreshRequest, _ ...grpc.CallOption) (*identityv1.RefreshResponse, error) {
	f.refresh = r
	return &identityv1.RefreshResponse{Session: &identityv1.Session{UserId: "d1"}}, nil
}

type fakeTrip struct {
	tripv1.TripServiceClient
	trip  *tripv1.Trip
	asked *tripv1.GetLiveRouteRequest
	route *tripv1.LiveRoute
	nav   *tripv1.GetNavigationRequest
	turns []*tripv1.Turn
}

func (f *fakeTrip) GetNavigation(_ context.Context, r *tripv1.GetNavigationRequest, _ ...grpc.CallOption) (*tripv1.GetNavigationResponse, error) {
	f.nav = r
	return &tripv1.GetNavigationResponse{Route: f.route, Turns: f.turns}, nil
}

func (f *fakeTrip) GetLiveRoute(_ context.Context, r *tripv1.GetLiveRouteRequest, _ ...grpc.CallOption) (*tripv1.GetLiveRouteResponse, error) {
	f.asked = r
	return &tripv1.GetLiveRouteResponse{Route: f.route}, nil
}

type env struct {
	trip     *fakeTrip
	h        http.Handler
	identity *fakeIdentity
	dispatch *fakeDispatch
	supply   *fakeSupply
	pricing  *fakePricing
	maps     *fakeMaps
}

func newEnv(t *testing.T) *env {
	t.Helper()
	spec, err := driverapi.GetSpec()
	if err != nil {
		t.Fatal(err)
	}
	e := &env{trip: &fakeTrip{}, dispatch: &fakeDispatch{}, supply: &fakeSupply{}, pricing: &fakePricing{}, identity: &fakeIdentity{}, maps: &fakeMaps{}}
	kit := bffkit.New(bffkit.Config{Name: "driver-bff", Spec: spec, Routes: Routes(), Auth: headerAuth{}})
	e.h = Handler(kit, New(Clients{Trip: e.trip, Dispatch: e.dispatch, Supply: e.supply, Pricing: e.pricing, Identity: e.identity, Maps: e.maps}, bffkit.DevAttestor{}))
	return e
}

func (e *env) do(t *testing.T, method, path, token, body string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	r := httptest.NewRequest(method, path, rd)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Idempotency-Key", "key-0000001")
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	var m map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &m)
	return w, m
}

func TestEveryOperationHasAPolicy(t *testing.T) {
	spec, _ := driverapi.GetSpec()
	if bad := bffkit.CheckRoutes(spec, Routes()); len(bad) > 0 {
		t.Fatal(bad)
	}
}

func TestUnconfirmedDeviceOnlyManagesTheAccount(t *testing.T) {
	e := newEnv(t)
	if res, m := e.do(t, "GET", "/v1/me", "d1,unconfirmed", ""); res.Code != 200 || m["driver_id"] != "d1" {
		t.Fatalf("me: %d %v", res.Code, m)
	}
	res, m := e.do(t, "POST", "/v1/online", "d1,unconfirmed", `{"vehicle_id":"22222222-2222-2222-2222-222222222222"}`)
	if res.Code != 403 || m["type"] != "https://errors.identity.rh/DEVICE_NOT_CONFIRMED" || e.supply.online != 0 {
		t.Fatalf("online before liveness: %d %v", res.Code, m)
	}
	if res, _ := e.do(t, "POST", "/v1/online", "d1", `{"vehicle_id":"22222222-2222-2222-2222-222222222222"}`); res.Code != 200 {
		t.Fatalf("online: %d", res.Code)
	}
}

func TestAcceptOfferIsTheDriversWithinTheCountdown(t *testing.T) {
	e := newEnv(t)
	res, m := e.do(t, "POST", "/v1/offers/33333333-3333-3333-3333-333333333333/accept", "d1", "")
	if res.Code != 200 || m["trip_id"] != "t1" {
		t.Fatalf("%d %v", res.Code, m)
	}
	a := e.dispatch.accept
	if a.GetDriverId() != "d1" || a.GetRequestId() != "key-0000001" || a.GetOfferId() != "33333333-3333-3333-3333-333333333333" {
		t.Fatalf("accept %v", a)
	}
	if e.dispatch.deadline <= 0 || e.dispatch.deadline > 1500*time.Millisecond {
		t.Fatalf("deadline %v", e.dispatch.deadline)
	}
}

func TestActiveOfferShowsAreasInDegrees(t *testing.T) {
	e := newEnv(t)
	_, m := e.do(t, "GET", "/v1/offers/active", "d1", "")
	o := m["offer"].(map[string]any)
	if o["pickup_area"].(map[string]any)["lat"] != 3.139 || o["est_earnings_minor"] != 1500.0 || m["remaining_ms"] != 9000.0 {
		t.Fatalf("%v", m)
	}
}

func TestSurgeMapForTheDriversCity(t *testing.T) {
	e := newEnv(t)
	if _, m := e.do(t, "GET", "/v1/surge-map?tier=car", "d1,KUL", ""); e.pricing.city != "KUL" || e.supply.driverReads != 0 || m["version"] != "v1" {
		t.Fatalf("token city: %s %v", e.pricing.city, m)
	}
	if e.do(t, "GET", "/v1/surge-map?tier=car", "d1", ""); e.pricing.city != "PEN" || e.supply.driverReads != 1 {
		t.Fatalf("profile city: %s", e.pricing.city)
	}
}

func TestAttestationVerdictReachesIdentity(t *testing.T) {
	e := newEnv(t)
	e.do(t, "POST", "/v1/auth/otp", "", `{"phone":"+60123456789","device_id":"dev1","attestation":"dev-passed"}`)
	if e.identity.start.GetAttestation() != "PASSED" || e.identity.start.GetRole() != "DRIVER" {
		t.Fatalf("start %v", e.identity.start)
	}
	e.do(t, "POST", "/v1/auth/otp", "", `{"phone":"+60123456789","device_id":"dev1","attestation":"forged"}`)
	if e.identity.start.GetAttestation() != "UNKNOWN" {
		t.Fatalf("unverifiable token: %v", e.identity.start)
	}
	// A refresh without a new attestation keeps the device's last verdict.
	e.do(t, "POST", "/v1/auth/refresh", "", `{"refresh_token":"r","device_id":"dev1"}`)
	if e.identity.refresh.GetAttestation() != "" || e.identity.refresh.GetRequestId() != "key-0000001" {
		t.Fatalf("refresh %v", e.identity.refresh)
	}
}

func (f *fakeTrip) GetActiveTrip(context.Context, *tripv1.GetActiveTripRequest, ...grpc.CallOption) (*tripv1.GetActiveTripResponse, error) {
	return &tripv1.GetActiveTripResponse{Trip: f.trip}, nil
}

// The driver's clock also says when they may leave (trip TSD §5.8).
func TestWaitingClock(t *testing.T) {
	e := newEnv(t)
	e.trip.trip = &tripv1.Trip{TripId: "11111111-1111-1111-1111-111111111111", DriverId: "d1", State: "DRIVER_ARRIVED",
		Waiting: &tripv1.Waiting{StartedAtMs: 1000, PaidFromMs: 181000, NoShowFromMs: 301000, PerMinuteSen: 30}}
	res, m := e.do(t, "GET", "/v1/trips/active", "d1", "")
	trip, _ := m["trip"].(map[string]any)
	w, _ := trip["waiting"].(map[string]any)
	if res.Code != 200 || w["started_at_ms"] != 1000.0 || w["paid_from_ms"] != 181000.0 || w["no_show_from_ms"] != 301000.0 || w["per_minute_minor"] != 30.0 {
		t.Fatalf("%d %v", res.Code, m)
	}
}

// Who the driver meets, and the rider's note (identity TSD §5.9, trip TSD §5.10): only on the driver's own
// trip, and the trip goes out also when identity does not answer.
func TestRiderNameAndNote(t *testing.T) {
	e := newEnv(t)
	e.identity.name = "Mei Ling"
	e.trip.trip = &tripv1.Trip{TripId: "11111111-1111-1111-1111-111111111111", RiderId: "r9", DriverId: "someone-else", Note: "blue shirt"}
	if _, m := e.do(t, "GET", "/v1/trips/active", "d1", ""); m["trip"] != nil || e.identity.asked != "" {
		t.Fatalf("another driver's trip: %v, asked for %q", m, e.identity.asked)
	}
	e.trip.trip.DriverId = "d1"
	_, m := e.do(t, "GET", "/v1/trips/active", "d1", "")
	trip, _ := m["trip"].(map[string]any)
	if trip["rider_name"] != "Mei Ling" || trip["note"] != "blue shirt" || e.identity.asked != "r9" {
		t.Fatalf("%v, asked for %q", trip, e.identity.asked)
	}
	e.identity.err, e.trip.trip.Note = errors.New("identity is down"), ""
	res, m := e.do(t, "GET", "/v1/trips/active", "d1", "")
	trip, _ = m["trip"].(map[string]any)
	if _, has := trip["rider_name"]; res.Code != 200 || trip["trip_id"] == nil || has || trip["note"] != nil {
		t.Fatalf("without identity: %d %v", res.Code, m)
	}
}

// What the two points are called, and what is near the car for a call to 999 (trip TSD §5.9).
func TestPlaceNames(t *testing.T) {
	e := newEnv(t)
	e.trip.trip = &tripv1.Trip{TripId: "11111111-1111-1111-1111-111111111111", DriverId: "d1", State: "DRIVER_ASSIGNED",
		PickupPlace: &tripv1.Place{Name: "Suria KLCC", Street: "Jalan Ampang", Area: "Kampung Cendana", DistanceM: 80}}
	_, m := e.do(t, "GET", "/v1/trips/active", "d1", "")
	trip, _ := m["trip"].(map[string]any)
	p, _ := trip["pickup_place"].(map[string]any)
	if len(p) != 4 || p["distance_m"] != 80.0 || p["name"] != "Suria KLCC" || p["street"] != "Jalan Ampang" || p["area"] != "Kampung Cendana" || trip["dropoff_place"] != nil {
		t.Fatalf("%v", trip)
	}
	const at = `{"point":{"lat":3.1579,"lng":101.7116}}`
	if res, m := e.do(t, "POST", "/v1/places/at", "d1", at); res.Code != 200 || len(m) != 0 {
		t.Fatalf("nothing near: %d %v", res.Code, m)
	}
	e.maps.place = &mapsv1.Place{Name: "Ampang Park", Street: "Jalan Ampang", PlaceId: "osm:node:1", Address: "Jalan Ampang, Kuala Lumpur", Category: "STATION", DistanceM: 40}
	res, m := e.do(t, "POST", "/v1/places/at", "d1", at)
	p, _ = m["place"].(map[string]any)
	if res.Code != 200 || len(p) != 4 || p["name"] != "Ampang Park" || p["address"] != "Jalan Ampang, Kuala Lumpur" || p["category"] != "STATION" || p["distance_m"] != 40.0 || e.maps.asked.GetPoint().GetLatE7() != 31579000 {
		t.Fatalf("%d %v, asked %v", res.Code, m, e.maps.asked)
	}
}

type fakeMaps struct {
	mapsv1.MapsServiceClient
	asked *mapsv1.ReverseGeocodeRequest
	place *mapsv1.Place
}

func (f *fakeMaps) ReverseGeocode(_ context.Context, r *mapsv1.ReverseGeocodeRequest, _ ...grpc.CallOption) (*mapsv1.ReverseGeocodeResponse, error) {
	f.asked = r
	return &mapsv1.ReverseGeocodeResponse{Place: f.place}, nil
}

// The road ahead is the token's driver's; an unconfirmed device does not get it, and no route is
// an empty object.
func TestTripRoute(t *testing.T) {
	e := newEnv(t)
	const path = "/v1/trips/11111111-1111-1111-1111-111111111111/route"
	if res, _ := e.do(t, "GET", path, "d1,unconfirmed", ""); res.Code != 403 || e.trip.asked != nil {
		t.Fatalf("unconfirmed device: %d", res.Code)
	}
	if res, m := e.do(t, "GET", path, "d1", ""); res.Code != 200 || len(m) != 0 || e.trip.asked.GetUserId() != "d1" {
		t.Fatalf("no route: %d %v", res.Code, m)
	}
	e.trip.route = &tripv1.LiveRoute{Leg: "TO_PICKUP", Polyline: "abc", DistanceM: 900, DurationS: 135, PositionAtMs: 7}
	res, m := e.do(t, "GET", path, "d1", "")
	r, _ := m["route"].(map[string]any)
	if res.Code != 200 || r["leg"] != "TO_PICKUP" || r["polyline"] != "abc" || r["duration_s"] != 135.0 || r["traffic"] == nil {
		t.Fatalf("%d %v", res.Code, m)
	}
}

// Navigation takes the phone's position in the body, needs no Idempotency-Key, and answers with
// arrays the app can walk.
func TestNavigateTrip(t *testing.T) {
	e := newEnv(t)
	const path = "/v1/trips/11111111-1111-1111-1111-111111111111/navigation"
	const body = `{"position":{"lat":3.1579,"lng":101.7123},"accuracy_m":6.4,"heading_deg":359.7,"speed_mps":12.34}`
	if res, _ := e.do(t, "POST", path, "d1,unconfirmed", body); res.Code != 403 || e.trip.nav != nil {
		t.Fatalf("unconfirmed device: %d", res.Code)
	}
	for _, bad := range []string{`{}`, `{"position":{"lat":3,"lng":101},"heading_deg":361}`, `{"position":{"lat":3,"lng":101},"speed_mps":-1}`} {
		if res, _ := e.do(t, "POST", path, "d1", bad); res.Code != 422 || e.trip.nav != nil {
			t.Fatalf("%s: %d", bad, res.Code)
		}
	}
	res, m := e.do(t, "POST", path, "d1", body)
	n := e.trip.nav
	if res.Code != 200 || len(m) != 0 || n.GetDriverId() != "d1" || n.GetPosition().GetLatE7() != 31579000 || n.GetPosition().GetLngE7() != 1017123000 ||
		n.GetAccuracyM() != 6 || n.HeadingDeg == nil || n.GetHeadingDeg() != 360 || n.GetSpeedDmps() != 123 {
		t.Fatalf("no road: %d %v, asked %v", res.Code, m, n)
	}
	e.trip.route = &tripv1.LiveRoute{Leg: "TO_DROPOFF", Polyline: "abc"}
	if res, m = e.do(t, "POST", path, "d1", `{"position":{"lat":3.1579,"lng":101.7123}}`); res.Code != 200 || e.trip.nav.HeadingDeg != nil ||
		len(m["turns"].([]any)) != 0 {
		t.Fatalf("turns switched off: %d %v", res.Code, m)
	}
	e.trip.turns = []*tripv1.Turn{{AtIndex: 3, EndIndex: 3, Kind: "EXIT_LEFT", ExitNumber: "222", Lanes: []*tripv1.Lane{{Arrows: []string{"LEFT"}, Use: true}, {}}}}
	_, m = e.do(t, "POST", path, "d1", body)
	turn := m["turns"].([]any)[0].(map[string]any)
	lanes := turn["lanes"].([]any)
	if turn["kind"] != "EXIT_LEFT" || turn["exit_number"] != "222" || turn["road"] != nil || turn["toward"] == nil || turn["route_numbers"] == nil ||
		len(lanes) != 2 || lanes[1].(map[string]any)["arrows"] == nil {
		t.Fatalf("%v", turn)
	}
}

// What an app below the minimum version may still call: enough to finish a trip, never to
// begin one (ADR-0006). A route added here needs that reason.
func TestOutdatedAppRoutes(t *testing.T) {
	want := []string{
		"GET /v1/trips/active",
		"GET /v1/trips/{tripId}/route",
		"POST /v1/auth/logout",
		"POST /v1/auth/refresh",
		"POST /v1/offline",
		"POST /v1/trips/{tripId}/arrived",
		"POST /v1/trips/{tripId}/cancel",
		"POST /v1/trips/{tripId}/complete",
		"POST /v1/trips/{tripId}/navigation",
		"POST /v1/trips/{tripId}/start",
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
