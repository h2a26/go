//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"github.com/uber/h3-go/v4"
	"google.golang.org/protobuf/proto"

	"github.com/h2a26/go/gen/openapi/driverapi"
	"github.com/h2a26/go/gen/openapi/opsapi"
	"github.com/h2a26/go/gen/openapi/riderapi"
	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
)

const (
	riderBFF  = "http://localhost:8100/v1"
	driverBFF = "http://localhost:8200/v1"
	devOTP    = "123456"
	tier      = "car"
)

// run is what the steps share.
type run struct {
	cleanup         func(func()) // the whole test's, so a step's streams outlive the step
	pickup, dropoff [2]float64
	start           time.Time

	driver                *app
	driverPhone, driverID string
	driverRefresh         string
	vehicleID             string
	driverApp             *device

	rider                *app
	riderPhone, riderID  string
	riderApp             *device
	cardID               string
	tripID, bookingTrace string
	fare                 int64
	dropoff2             [2]float64 // the second ride's
	booked, accepted     time.Time

	audits []string // audit IDs of the ops writes
}

// step runs f as a subtest and stops the test when it fails: later steps need its result.
func step(t *testing.T, name string, f func(t *testing.T)) {
	t.Helper()
	if !t.Run(name, f) {
		t.FailNow()
	}
}

// TestBookingPath drives one ride through the BFFs and the device gateway: a driver signs up,
// is approved by ops and goes online; a rider books; the driver accepts the offer from the
// stream, arrives, starts and completes; ops suspends and reactivates the driver. Then it
// checks the booking's trace in Tempo, the audit records and the services' logs (ADR-0014 D8).
func TestBookingPath(t *testing.T) {
	r := &run{start: time.Now(), cleanup: t.Cleanup}
	// A random pickup within 12 km of central Kuala Lumpur, so runs do not meet each other's
	// drivers; the drop-off about 200 m south-west of it, a short drive at a believable speed.
	a, d := rand.Float64()*2*math.Pi, rand.Float64()*0.11
	r.pickup = [2]float64{round6(3.1390 + d*math.Sin(a)), round6(101.6869 + d*math.Cos(a))}
	r.dropoff = [2]float64{round6(r.pickup[0] - 0.0013), round6(r.pickup[1] - 0.0013)}

	step(t, "driver signs up and onboards", r.driverSignsUp)
	step(t, "ops approves the documents", r.opsApproves)
	step(t, "driver passes liveness and goes online", r.driverGoesOnline)
	step(t, "rider signs up and sees the car", r.riderSeesCar)
	step(t, "rider adds a card on the provider's page", r.riderAddsCard)
	step(t, "rider books, replays and reuses the key", r.riderBooks)
	step(t, "driver accepts the offer from the stream", r.driverAccepts)
	step(t, "another rider cannot see the trip", r.otherRiderRefused)
	step(t, "driver arrives, starts and completes", r.driverCompletes)
	step(t, "the card is charged and the driver earns", r.paidAndEarned)
	step(t, "a failed capture blocks the rider until paid", r.unpaidBlocks)
	step(t, "ops suspends and reactivates the driver", r.opsEnforces)
	step(t, "ops writes are audited before and after", r.auditRecorded)
	step(t, "the booking is one trace", r.oneTrace)
	step(t, "service logs carry the trace and no PII", r.logsClean)
}

func round6(v float64) float64 { return math.Round(v*1e6) / 1e6 }

func (r *run) driverSignsUp(t *testing.T) {
	r.driverPhone = "+60139" + digits(6)
	r.driver = &app{base: driverBFF, device: "drv-" + uuid.NewString()[:8]}
	sess := signUp(t, r.driver, r.driverPhone, "Pixel 9")
	r.driverID, r.driverRefresh = sess.UserId, sess.RefreshToken

	// identity's UserCreated reaches driver-supply asynchronously.
	if err := eventually(context.Background(), 15*time.Second, func() error {
		if res := r.driver.do(t, http.MethodGet, "/me", nil); res.status != http.StatusOK {
			return fmt.Errorf("GET /me: %s", res)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	res := r.driver.do(t, http.MethodPost, "/online", driverapi.OnlineRequest{VehicleId: uuid.NewString()})
	if res.status < 400 {
		t.Fatalf("online before onboarding: %s", res)
	}
	var me driverapi.Driver
	r.driver.do(t, http.MethodPut, "/me/profile", driverapi.ProfileRequest{City: "KUL", DisplayName: "Aminah",
		LegalName: "Aminah binti Ali", IcNumber: digits(12)}).expect(t, http.StatusOK, &me)
	var v driverapi.Vehicle
	r.driver.do(t, http.MethodPost, "/vehicles", driverapi.VehicleRequest{Plate: "WXY " + digits(4), Make: "Perodua",
		Model: "Myvi", Colour: "Silver", Year: 2023, Seats: 4}).expect(t, http.StatusCreated, &v)
	r.vehicleID = v.VehicleId
	expires := openapi_types.Date{Time: time.Date(2027, 12, 31, 0, 0, 0, 0, time.UTC)}
	for _, k := range []driverapi.DocumentRequestKind{driverapi.MYKAD, driverapi.LICENCE, driverapi.PSV, driverapi.VEHREG,
		driverapi.EVP, driverapi.INSURANCE, driverapi.PHOTOVEHICLE} {
		doc := driverapi.DocumentRequest{Kind: k}
		switch k {
		case driverapi.VEHREG, driverapi.EVP, driverapi.INSURANCE, driverapi.PHOTOVEHICLE:
			doc.VehicleId = &r.vehicleID
		}
		switch k {
		case driverapi.LICENCE, driverapi.PSV, driverapi.EVP, driverapi.INSURANCE:
			doc.ExpiresOn = &expires
		}
		r.driver.do(t, http.MethodPost, "/documents", doc).expect(t, http.StatusCreated, nil)
	}
	r.driver.do(t, http.MethodPost, "/onboarding/submit", nil).expect(t, http.StatusOK, &me)
}

func (r *run) opsApproves(t *testing.T) {
	cs1 := signInStaff(t, "cs1")
	cs1.do(t, http.MethodGet, "/review-queue", nil).refused(t, http.StatusForbidden, "https://errors.ops-bff.rh/ROLE_REQUIRED")

	rev := signInStaff(t, "reviewer")
	rev.do(t, http.MethodGet, "/review-queue?limit=10", nil).expect(t, http.StatusOK, &opsapi.ReviewQueue{})
	noCSRF := *rev
	noCSRF.csrf = "wrong"
	noCSRF.do(t, http.MethodPost, "/documents/"+uuid.NewString()+"/review", opsapi.ReviewRequest{Approve: true, Note: "checked"}).
		refused(t, http.StatusForbidden, "https://errors.ops-bff.rh/CSRF_TOKEN_INVALID")

	var d opsapi.Driver
	rev.do(t, http.MethodGet, "/drivers/"+r.driverID, nil).expect(t, http.StatusOK, &d)
	if d.Documents == nil || len(*d.Documents) != 7 {
		t.Fatalf("want 7 documents for review, got %+v", d.Documents)
	}
	for _, doc := range *d.Documents {
		var out opsapi.ActionResult
		rev.do(t, http.MethodPost, "/documents/"+doc.DocumentId+"/review",
			opsapi.ReviewRequest{Approve: true, Note: "checked against the originals"}).expect(t, http.StatusOK, &out)
		r.audits = append(r.audits, out.AuditId)
	}
}

func (r *run) driverGoesOnline(t *testing.T) {
	r.driver.do(t, http.MethodPost, "/training", driverapi.TrainingRequest{QuizPassed: true}).expect(t, http.StatusOK, nil)
	var me driverapi.Driver
	r.driver.do(t, http.MethodPost, "/terms", driverapi.TermsRequest{Version: "2026-11"}).expect(t, http.StatusOK, &me)
	if me.Status != "ACTIVE" {
		t.Fatalf("after onboarding the driver is %s, want ACTIVE", me.Status)
	}
	// The device is unconfirmed (dev_ok=false) until liveness passes.
	r.driver.do(t, http.MethodPost, "/online", driverapi.OnlineRequest{VehicleId: r.vehicleID}).
		refused(t, http.StatusForbidden, "https://errors.identity.rh/DEVICE_NOT_CONFIRMED")
	var ls driverapi.LivenessSession
	r.driver.do(t, http.MethodPost, "/liveness", driverapi.LivenessRequest{Purpose: driverapi.NEWDEVICE}).
		expect(t, http.StatusCreated, &ls)
	var lr driverapi.LivenessResult
	r.driver.do(t, http.MethodPost, "/liveness/"+ls.SessionId+"/complete", nil).expect(t, http.StatusOK, &lr)
	if lr.Result != "PASSED" {
		t.Fatalf("liveness %s", lr.Result)
	}
	refresh(t, r.driver, r.driverRefresh)

	var on driverapi.OnlineStatus
	r.driver.do(t, http.MethodPost, "/online", driverapi.OnlineRequest{VehicleId: r.vehicleID}).expect(t, http.StatusOK, &on)
	if on.Status != "ONLINE" {
		t.Fatalf("online: %+v", on)
	}
	r.driverApp = connectDevice(r.driver.token)
	r.driverApp.report(r.pickup[0], r.pickup[1])
	r.cleanup(func() {
		r.driverApp.close()
		r.driver.offline() // best effort: the driver may be offline already
	})
}

func (r *run) riderSeesCar(t *testing.T) {
	r.riderPhone = "+60137" + digits(6)
	r.rider = &app{base: riderBFF, device: "rdr-" + uuid.NewString()[:8]}
	r.riderID = signUp(t, r.rider, r.riderPhone, "Pixel 8").UserId
	r.riderApp = connectDevice(r.rider.token)
	r.cleanup(r.riderApp.close)

	cell, err := h3.LatLngToCell(h3.LatLng{Lat: r.pickup[0], Lng: r.pickup[1]}, 8)
	if err != nil {
		t.Fatal(err)
	}
	var nv riderapi.NearbyVehicles
	if err := eventually(context.Background(), 20*time.Second, func() error {
		res := r.rider.do(t, http.MethodGet, "/nearby-vehicles?cell="+cell.String()+"&tier="+tier, nil)
		if res.status != http.StatusOK {
			return fmt.Errorf("nearby: %s", res)
		}
		res.expect(t, http.StatusOK, &nv)
		if len(nv.Vehicles) == 0 {
			return fmt.Errorf("no car in %s yet", cell)
		}
		if cc := res.header.Get("Cache-Control"); cc != "public, max-age=3" {
			return fmt.Errorf("Cache-Control %q", cc)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func (r *run) riderBooks(t *testing.T) {
	tiers := []riderapi.Tier{tier}
	var q riderapi.Quotes
	r.rider.do(t, http.MethodPost, "/quotes", riderapi.QuoteRequest{Tiers: &tiers,
		Pickup: riderapi.LatLng{Lat: r.pickup[0], Lng: r.pickup[1]}, Dropoff: riderapi.LatLng{Lat: r.dropoff[0], Lng: r.dropoff[1]}}).
		expect(t, http.StatusOK, &q)
	if len(q.Offers) == 0 || q.Offers[0].NoSupply != nil && *q.Offers[0].NoSupply {
		t.Fatalf("no quote with supply: %+v", q)
	}
	book := riderapi.BookRequest{QuoteId: q.Offers[0].QuoteId, SignedQuote: q.Offers[0].SignedQuote, PaymentMethodId: r.cardID}
	tp, trace := traceparent()
	key := uuid.NewString()
	r.booked = time.Now()
	var b riderapi.Booking
	r.rider.do(t, http.MethodPost, "/trips", book, withKey(key), withHeader("traceparent", tp)).expect(t, http.StatusCreated, &b)
	r.tripID, r.bookingTrace = b.TripId, trace

	// The same key and body: the first answer again, marked as a replay.
	var again riderapi.Booking
	res := r.rider.do(t, http.MethodPost, "/trips", book, withKey(key))
	res.expect(t, http.StatusCreated, &again)
	if again.TripId != b.TripId || res.header.Get("Idempotent-Replayed") != "true" {
		t.Fatalf("replay: trip %s (first %s), Idempotent-Replayed=%q", again.TripId, b.TripId, res.header.Get("Idempotent-Replayed"))
	}
	note := "gate B"
	book.Note = &note
	r.rider.do(t, http.MethodPost, "/trips", book, withKey(key)).
		refused(t, http.StatusUnprocessableEntity, "https://errors.rider-bff.rh/IDEMPOTENCY_KEY_REUSED")
}

func (r *run) driverAccepts(t *testing.T) {
	if got := traceOf(r.acceptOffer(t, r.tripID)); got != r.bookingTrace {
		t.Fatalf("offer frame trace %s, booking trace %s", got, r.bookingTrace)
	}
	r.accepted = time.Now()

	// The rider's app hears of the assignment over its stream, in the same trace.
	u := r.riderApp.await(t, "TripUpdated", func(e *devicev1.DeviceEnvelope) bool {
		var tu tripv1.TripUpdated
		return proto.Unmarshal(e.GetPayload(), &tu) == nil && tu.GetTripId() == r.tripID && tu.GetState() == "DRIVER_ASSIGNED"
	}, 15*time.Second)
	if got := traceOf(u.GetTraceparent()); got != r.bookingTrace {
		t.Fatalf("rider's TripUpdated trace %s, booking trace %s", got, r.bookingTrace)
	}
	var at riderapi.ActiveTrip
	r.rider.do(t, http.MethodGet, "/trips/active", nil).expect(t, http.StatusOK, &at)
	if at.Trip == nil || at.Trip.TripId != r.tripID || at.Trip.State != "DRIVER_ASSIGNED" || at.Trip.Driver == nil {
		t.Fatalf("rider's active trip: %+v", at.Trip)
	}
}

// acceptOffer waits for the offer of tripID on the driver's stream and accepts it in the
// offer's trace, which it returns.
func (r *run) acceptOffer(t *testing.T, tripID string) string {
	t.Helper()
	e := r.driverApp.await(t, "OfferCreated", func(e *devicev1.DeviceEnvelope) bool {
		var o devicev1.OfferCreated
		return proto.Unmarshal(e.GetPayload(), &o) == nil && o.GetTripId() == tripID
	}, 60*time.Second)
	var o devicev1.OfferCreated
	_ = proto.Unmarshal(e.GetPayload(), &o)
	var acc driverapi.Accepted
	r.driver.do(t, http.MethodPost, "/offers/"+o.GetOfferId()+"/accept", nil, withHeader("traceparent", e.GetTraceparent())).
		expect(t, http.StatusOK, &acc)
	if acc.TripId != tripID {
		t.Fatalf("accepted trip %s, want %s", acc.TripId, tripID)
	}
	return e.GetTraceparent()
}

func (r *run) otherRiderRefused(t *testing.T) {
	other := &app{base: riderBFF, device: "rdr-" + uuid.NewString()[:8]}
	signUp(t, other, "+60137"+digits(6), "Pixel 7")
	other.do(t, http.MethodGet, "/trips/"+r.tripID, nil).refused(t, http.StatusNotFound, "https://errors.trip.rh/TRIP_NOT_FOUND")
	other.do(t, http.MethodPost, "/trips/"+r.tripID+"/cancel", riderapi.CancelRequest{Reason: "CHANGED_MIND"}).
		refused(t, http.StatusNotFound, "https://errors.trip.rh/TRIP_NOT_FOUND")
}

func (r *run) driverCompletes(t *testing.T) {
	r.fare = r.drive(t, r.tripID, r.dropoff)
	var v riderapi.TripView
	r.rider.do(t, http.MethodGet, "/trips/"+r.tripID, nil).expect(t, http.StatusOK, &v)
	if v.State != "COMPLETED" || v.FinalFareMinor == nil || *v.FinalFareMinor != r.fare {
		t.Fatalf("rider sees %s, fare %v (driver saw %d)", v.State, v.FinalFareMinor, r.fare)
	}
}

// drive takes an assigned trip through arrival and start to the drop-off and completes it
// there with the last point the gateway took; it returns the final fare.
func (r *run) drive(t *testing.T, tripID string, to [2]float64) int64 {
	t.Helper()
	r.driver.do(t, http.MethodPost, "/trips/"+tripID+"/arrived", nil).expect(t, http.StatusNoContent, nil)
	r.driver.do(t, http.MethodPost, "/trips/"+tripID+"/start", driverapi.StartRequest{}).expect(t, http.StatusNoContent, nil)
	// At a believable speed: location takes a jump faster than 200 km/h for a spoofed position
	// and keeps the driver out of dispatch for ten minutes. 20 m a report is at most ~150 km/h.
	cur := *r.driverApp.pos.Load()
	dy, dx := (to[0]-cur[0])*111_320, (to[1]-cur[1])*111_320*math.Cos(cur[0]*math.Pi/180)
	steps := max(1, int(math.Ceil(math.Hypot(dx, dy)/20)))
	for i := 1; i <= steps; i++ {
		f := float64(i) / float64(steps)
		r.driverApp.moveTo(cur[0]+(to[0]-cur[0])*f, cur[1]+(to[1]-cur[1])*f)
		r.driverApp.awaitAcks(t, 1)
	}
	r.driverApp.awaitAcks(t, 2) // one surely sent from the drop-off
	var done driverapi.Completed
	r.driver.do(t, http.MethodPost, "/trips/"+tripID+"/complete", driverapi.CompleteRequest{FinalSeq: int64(r.driverApp.lastSeq.Load()),
		FinalPoint: driverapi.LatLng{Lat: to[0], Lng: to[1]}}).expect(t, http.StatusOK, &done)
	// pricing finalises the fare while the request waits (trip TSD §5.3).
	if done.Pending || done.FareMinor == nil || *done.FareMinor <= 0 {
		t.Fatalf("complete: %+v", done)
	}
	return *done.FareMinor
}

// book quotes from -> to and books it with the payment method, returning the answer.
func (r *run) book(t *testing.T, from, to [2]float64, method string) result {
	t.Helper()
	tiers := []riderapi.Tier{tier}
	var q riderapi.Quotes
	r.rider.do(t, http.MethodPost, "/quotes", riderapi.QuoteRequest{Tiers: &tiers,
		Pickup: riderapi.LatLng{Lat: from[0], Lng: from[1]}, Dropoff: riderapi.LatLng{Lat: to[0], Lng: to[1]}}).
		expect(t, http.StatusOK, &q)
	if len(q.Offers) == 0 {
		t.Fatalf("no quote: %+v", q)
	}
	return r.rider.do(t, http.MethodPost, "/trips", riderapi.BookRequest{QuoteId: q.Offers[0].QuoteId,
		SignedQuote: q.Offers[0].SignedQuote, PaymentMethodId: method}, withKey(uuid.NewString()))
}

// unpaidBlocks is PAY-FR-04 and PAY-BR-05 across the services: a second ride on a card that
// authorises but declines every capture ends UNPAID once the schedule runs out; payments
// blocks the rider, trip refuses the next booking, and paying with the good card settles
// the trip and lifts the block.
func (r *run) unpaidBlocks(t *testing.T) {
	broke := r.addCard(t, "4000000000009995")
	r.dropoff2 = [2]float64{round6(r.dropoff[0] + 0.0006), round6(r.dropoff[1] - 0.0006)}
	var b riderapi.Booking
	r.book(t, r.dropoff, r.dropoff2, broke).expect(t, http.StatusCreated, &b)
	r.acceptOffer(t, b.TripId)
	fare := r.drive(t, b.TripId, r.dropoff2)

	var p riderapi.TripPayment
	if err := eventually(context.Background(), 30*time.Second, func() error {
		r.rider.do(t, http.MethodGet, "/trips/"+b.TripId+"/payment", nil).expect(t, http.StatusOK, &p)
		if p.Status != "UNPAID" {
			return fmt.Errorf("payment %s", p.Status)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var o riderapi.Outstanding
	r.rider.do(t, http.MethodGet, "/outstanding", nil).expect(t, http.StatusOK, &o)
	if !o.Blocked || o.BlockingMinor != fare || len(o.Items) != 1 || o.Items[0].TripId != b.TripId || o.Items[0].Kind != "FAILED_CHARGE" {
		t.Fatalf("outstanding after a failed capture of %d: %+v", fare, o)
	}
	// trip hears of the block from payment.account.status.v1.
	if err := eventually(context.Background(), 15*time.Second, func() error {
		res := r.book(t, r.pickup, r.dropoff, r.cardID)
		if res.status == http.StatusCreated {
			t.Fatalf("booked while owing %d: %s", fare, res)
		}
		if res.problem().Type != "https://errors.trip.rh/UNPAID_BALANCE" {
			return fmt.Errorf("booking: %s", res)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	var paid riderapi.OutstandingPayment
	r.rider.do(t, http.MethodPost, "/outstanding/pay", riderapi.PayOutstandingRequest{MethodId: uuid.MustParse(r.cardID)},
		withKey(uuid.NewString())).expect(t, http.StatusOK, &paid)
	if paid.State != "CAPTURED" || paid.PaidMinor != fare {
		t.Fatalf("pay outstanding %d: %+v", fare, paid)
	}
	r.rider.do(t, http.MethodGet, "/trips/"+b.TripId+"/payment", nil).expect(t, http.StatusOK, &p)
	if p.Status != "SETTLED" {
		t.Fatalf("trip payment after paying: %s", p.Status)
	}
	var again riderapi.Booking
	if err := eventually(context.Background(), 15*time.Second, func() error {
		res := r.book(t, r.pickup, r.dropoff, r.cardID)
		if res.status != http.StatusCreated {
			return fmt.Errorf("booking after paying: %s", res)
		}
		res.expect(t, http.StatusCreated, &again)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r.rider.do(t, http.MethodPost, "/trips/"+again.TripId+"/cancel", riderapi.CancelRequest{Reason: "CHANGED_MIND"},
		withKey(uuid.NewString())).expect(t, http.StatusOK, nil)
}

// riderAddsCard runs the hosted card setup: the BFF opens a session at the provider, the app
// shows the provider's page (here the stand-in's form, test cards only), then confirms.
func (r *run) riderAddsCard(t *testing.T) {
	r.cardID = r.addCard(t, "4111111111111111")
	var ms riderapi.PaymentMethods
	r.rider.do(t, http.MethodGet, "/payment-methods", nil).expect(t, http.StatusOK, &ms)
	if len(ms.Methods) != 1 || ms.Methods[0].MethodId != r.cardID || ms.Methods[0].Last4 != "1111" || !ms.Methods[0].IsDefault {
		t.Fatalf("methods: %+v", ms.Methods)
	}
}

func (r *run) addCard(t *testing.T, number string) string {
	t.Helper()
	var cs riderapi.CardSetup
	r.rider.do(t, http.MethodPost, "/payment-methods/setup", nil).expect(t, http.StatusCreated, &cs)
	res, err := plain.PostForm(cs.RedirectUrl, url.Values{"number": {number}, "expiry": {"12/30"}, "cvc": {"123"}})
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("card page: %s", res.Status)
	}
	var m riderapi.PaymentMethod
	r.rider.do(t, http.MethodPost, "/payment-methods/confirm", riderapi.ConfirmCardRequest{SessionId: uuid.MustParse(cs.SessionId)}).
		expect(t, http.StatusCreated, &m)
	return m.MethodId
}

// paidAndEarned waits for the capture of the held card and checks the ledger's side: the
// driver's earnings for today (Malaysian business date) and payable balance.
func (r *run) paidAndEarned(t *testing.T) {
	var p riderapi.TripPayment
	if err := eventually(context.Background(), 20*time.Second, func() error {
		r.rider.do(t, http.MethodGet, "/trips/"+r.tripID+"/payment", nil).expect(t, http.StatusOK, &p)
		if p.Status != "PAID" {
			return fmt.Errorf("payment %s", p.Status)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var captured int64
	for _, c := range p.Charges {
		captured += c.CapturedMinor
	}
	if captured != r.fare || p.Charges[0].AuthorisedMinor < r.fare {
		t.Fatalf("captured %d of fare %d: %+v", captured, r.fare, p.Charges)
	}

	today := openapi_types.Date{Time: time.Now().In(time.FixedZone("MYT", 8*3600))}.String()
	var e driverapi.Earnings
	var b driverapi.Balance
	if err := eventually(context.Background(), 15*time.Second, func() error {
		r.driver.do(t, http.MethodGet, "/earnings?from="+today+"&to="+today, nil).expect(t, http.StatusOK, &e)
		r.driver.do(t, http.MethodGet, "/balance", nil).expect(t, http.StatusOK, &b)
		if e.Trips != 1 {
			return fmt.Errorf("earnings: %+v", e)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if e.NetMinor <= 0 || e.NetMinor >= r.fare || b.PayableMinor != e.NetMinor || b.OwedMinor != 0 {
		t.Fatalf("fare %d; earnings %+v; balance %+v", r.fare, e, b)
	}
}

func (r *run) opsEnforces(t *testing.T) {
	enf := opsapi.EnforcementRequest{ReasonCode: "SAFETY_REPORT", EvidenceCategory: "RIDER_REPORT", Note: "rider safety report"}
	signInStaff(t, "cs2").do(t, http.MethodPost, "/drivers/"+r.driverID+"/suspend", enf).
		refused(t, http.StatusForbidden, "https://errors.ops-bff.rh/ROLE_REQUIRED")

	safety := signInStaff(t, "safety")
	bad := map[string]any{"reason_code": enf.ReasonCode, "evidence_category": enf.EvidenceCategory, "note": enf.Note, "case_id": "SAF-77"}
	safety.do(t, http.MethodPost, "/drivers/"+r.driverID+"/suspend", bad).
		refused(t, http.StatusUnprocessableEntity, "https://errors.ops-bff.rh/VALIDATION_FAILED")

	caseID := uuid.New()
	enf.CaseId = &caseID
	var res opsapi.ActionResult
	safety.do(t, http.MethodPost, "/drivers/"+r.driverID+"/suspend", enf).expect(t, http.StatusOK, &res)
	r.audits = append(r.audits, res.AuditId)
	if res.DriverStatus == nil || *res.DriverStatus != "SUSPENDED" {
		t.Fatalf("suspend: %+v", res)
	}
	var me driverapi.Driver
	r.driver.do(t, http.MethodGet, "/me", nil).expect(t, http.StatusOK, &me)
	if me.Status != "SUSPENDED" {
		t.Fatalf("driver sees %s", me.Status)
	}
	r.driver.do(t, http.MethodPost, "/online", driverapi.OnlineRequest{VehicleId: r.vehicleID}).
		refused(t, http.StatusConflict, "https://errors.driver-supply.rh/NOT_ACTIVE")

	var d opsapi.Driver
	safety.do(t, http.MethodGet, "/drivers/"+r.driverID, nil).expect(t, http.StatusOK, &d)
	actionID := ""
	if d.Actions != nil {
		for _, a := range *d.Actions {
			if a.CaseId != nil && *a.CaseId == caseID {
				actionID = a.ActionId
			}
		}
	}
	if actionID == "" {
		t.Fatalf("no action with case %s: %+v", caseID, d.Actions)
	}
	safety.do(t, http.MethodPost, "/drivers/"+r.driverID+"/reactivate",
		opsapi.ReactivateRequest{ActionId: actionID, ReasonCode: "CLEARED", Note: "report not substantiated"}).expect(t, http.StatusOK, &res)
	r.audits = append(r.audits, res.AuditId)
	r.driver.do(t, http.MethodGet, "/me", nil).expect(t, http.StatusOK, &me)
	if me.Status != "ACTIVE" {
		t.Fatalf("after reactivation the driver is %s", me.Status)
	}
}

// signUp runs OTP sign-in on a fresh phone and device and keeps the access token.
func signUp(t *testing.T, a *app, phone, model string) riderapi.Session {
	t.Helper()
	att := "dev-passed"
	var ch riderapi.OtpChallenge
	a.do(t, http.MethodPost, "/auth/otp", riderapi.StartOtpRequest{Phone: phone, DeviceId: a.device, Attestation: &att}).
		expect(t, http.StatusOK, &ch)
	v := riderapi.VerifyOtpRequest{ChallengeId: ch.ChallengeId, Code: devOTP, DeviceId: a.device}
	v.Device.Platform, v.Device.Model = "android", &model
	var s riderapi.Session
	a.do(t, http.MethodPost, "/auth/verify", v).expect(t, http.StatusOK, &s)
	a.token = s.AccessToken
	return s
}

// refresh trades the refresh token for a new access token, which carries dev_ok once the
// device passed liveness.
func refresh(t *testing.T, a *app, token string) {
	t.Helper()
	att := "dev-passed"
	var s riderapi.Session
	a.do(t, http.MethodPost, "/auth/refresh", riderapi.RefreshRequest{RefreshToken: token, DeviceId: a.device, Attestation: &att}).
		expect(t, http.StatusOK, &s)
	a.token = s.AccessToken
}
