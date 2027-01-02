//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"github.com/uber/h3-go/v4"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/h2a26/go/gen/openapi/driverapi"
	"github.com/h2a26/go/gen/openapi/opsapi"
	"github.com/h2a26/go/gen/openapi/riderapi"
	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
	dispatchv1 "github.com/h2a26/go/gen/rh/dispatch/v1"
	safetyv1 "github.com/h2a26/go/gen/rh/safety/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/geo"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/internal/rpcpolicy"
	"github.com/h2a26/go/internal/valhalla"
)

const (
	riderBFF  = "http://localhost:8100/v1"
	driverBFF = "http://localhost:8200/v1"
	devOTP    = "123456"
	tier      = "car"
	// appealWords must never reach a log.
	appealWords = "the riders never came to the pickup"
)

// run is what the steps share.
type run struct {
	cleanup         func(func()) // the whole test's, so a step's streams outlive the step
	staffSessions   map[string]*staff
	pickup, dropoff [2]float64
	names           []string // of the two points, which no log may carry
	start           time.Time

	driver                *app
	driverPhone, driverID string
	driverRefresh         string
	vehicleID             string
	driverApp             *device

	rider                *app
	shareToken           string
	sosCaseID            string
	riderPhone, riderID  string
	riderApp             *device
	cardID               string
	pspBase              string // the stand-in PSP's server, for its sandbox controls
	payoutAccount        string // the driver's payout account number (E3)
	tripID, bookingTrace string
	fare                 int64
	dropoff2             [2]float64 // the second ride's
	booked, accepted     time.Time

	audits []string // audit IDs of the ops writes
	// voucherRefundID is the refund voucherRefund paid as a voucher.
	voucherRefundID string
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
	// Both on the road, as the apps place them, so the ride's trace map-matches well enough
	// (PRC-P-17) for the final fare to come from the matched distance. The drive sends a
	// point every 20 m at up to 2 s each, so a pickup whose road route detours (one-way
	// streets, a highway ramp) is drawn again: a 6 km route alone outlasts the test timeout.
	var route []geo.Point
	for try := 0; ; try++ {
		a, d := rand.Float64()*2*math.Pi, rand.Float64()*0.11
		r.pickup = [2]float64{round6(3.1390 + d*math.Sin(a)), round6(101.6869 + d*math.Cos(a))}
		r.dropoff = [2]float64{round6(r.pickup[0] - 0.0013), round6(r.pickup[1] - 0.0013)}
		route = roadRoute(t, r.pickup, r.dropoff)
		if geo.PathLength(route) <= 1500 {
			break
		}
		if try == 20 {
			t.Fatalf("no pickup with a road route under 1.5 km in %d tries", try+1)
		}
	}
	first, last := route[0], route[len(route)-1]
	r.pickup = [2]float64{round6(first.Lat), round6(first.Lng)}
	r.dropoff = [2]float64{round6(last.Lat), round6(last.Lng)}

	step(t, "driver signs up and onboards", r.driverSignsUp)
	step(t, "ops approves the documents", r.opsApproves)
	step(t, "driver passes liveness and goes online", r.driverGoesOnline)
	step(t, "rider signs up and sees the car", r.riderSeesCar)
	step(t, "rider adds a card on the provider's page", r.riderAddsCard)
	step(t, "a driver who cancels is free at once and the trip searches again", r.driverCancels)
	step(t, "both apps name the two points alike, and the offer only the parts of town", r.placeNames)
	step(t, "both apps get the waiting clock, and a cancel the driver asked for is free", r.driverAsks)
	step(t, "rider books, replays and reuses the key", r.riderBooks)
	step(t, "driver accepts the offer from the stream", r.driverAccepts)
	step(t, "another rider cannot see the trip", r.otherRiderRefused)
	step(t, "the rider shares the trip on a public page", r.riderShares)
	step(t, "driver arrives, starts and completes", r.driverCompletes)
	step(t, "the card is charged and the driver earns", r.paidAndEarned)
	step(t, "a refund goes back to the card and the driver bears it", r.refunded)
	step(t, "a failed capture blocks the rider until paid by DuitNow", r.unpaidBlocks)
	step(t, "another card becomes the default, and the first again when it goes", r.theDefaultCard)
	step(t, "ops suspends and reactivates the driver", r.opsEnforces)
	step(t, "a parameter change needs a second admin", r.paramsFourEyes)
	step(t, "a refund as a voucher comes off the next quote", r.voucherRefund)
	step(t, "the receipt adds up and shows the refunds", r.receipt)
	step(t, "the rider finds the ride in the list", r.rides)
	step(t, "Finance adjusts the books four-eyes and the statements balance", r.ledgerOfRecord)
	step(t, "the card payment settles three ways and Finance clears unexplained money", r.reconciled)
	step(t, "a disputed card payment is contested with its evidence and won", r.chargeback)
	step(t, "the driver steps up and adds a payout account in their own name", r.bankAccount)
	step(t, "the day's payout batch is made and a hold takes two to release", r.payouts)
	step(t, "the rider turns a refund voucher into a bank transfer", r.refundToBank)
	step(t, "the driver's week statement adds up", r.statement)
	step(t, "a driver without debt has nothing to pay by FPX", r.debtCheckout)
	step(t, "an SOS holds the driver until the safety lead clears it", r.sosCase)
	step(t, "the case keeps its evidence and a legal hold stops its purge", r.caseEvidence)
	step(t, "reports, a lost item and a block reach the safety team and dispatch", r.reportsAndBlocks)
	step(t, "mock location suspends the driver until the safety lead clears it", r.mockLocation)
	step(t, "repeated card adds need 3-D Secure, then are refused", r.cardTesting)
	step(t, "ops writes are audited before and after", r.auditRecorded)
	step(t, "services refuse callers not on their allowlist", r.callersChecked)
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
	// The car comes from the model and colour pickers (SVC-FR-04).
	var models driverapi.VehicleModels
	r.driver.do(t, http.MethodGet, "/vehicle-models?q=perodua+myvi", nil).expect(t, http.StatusOK, &models)
	if len(models.Models) != 1 || models.Models[0].PictureKey != "perodua-myvi" {
		t.Fatalf("model picker: %+v", models.Models)
	}
	var colours driverapi.Colours
	r.driver.do(t, http.MethodGet, "/colours", nil).expect(t, http.StatusOK, &colours)
	if !slices.Contains(colours.Colours, "SILVER") {
		t.Fatalf("colours: %v", colours.Colours)
	}
	silver := driverapi.VehicleRequestColourCodeSILVER
	var v driverapi.Vehicle
	r.driver.do(t, http.MethodPost, "/vehicles", driverapi.VehicleRequest{Plate: "WXY " + digits(4),
		ModelId: &models.Models[0].ModelId, ColourCode: &silver, Year: 2023}).expect(t, http.StatusCreated, &v)
	if v.Make == nil || *v.Make != "Perodua" || v.Seats == nil || *v.Seats != 4 || v.PictureKey == nil || *v.PictureKey != "perodua-myvi" {
		t.Fatalf("vehicle from the catalog: %+v", v)
	}
	r.vehicleID = v.VehicleId
	expires := openapi_types.Date{Time: time.Date(2027, 12, 31, 0, 0, 0, 0, time.UTC)}
	for _, k := range []driverapi.DocumentRequestKind{driverapi.DocumentRequestKindMYKAD, driverapi.DocumentRequestKindLICENCE, driverapi.DocumentRequestKindPSV, driverapi.DocumentRequestKindVEHREG,
		driverapi.DocumentRequestKindEVP, driverapi.DocumentRequestKindINSURANCE, driverapi.DocumentRequestKindPHOTOVEHICLE} {
		doc := driverapi.DocumentRequest{Kind: k, UploadIds: r.uploads(t, k)}
		switch k {
		case driverapi.DocumentRequestKindVEHREG, driverapi.DocumentRequestKindEVP, driverapi.DocumentRequestKindINSURANCE, driverapi.DocumentRequestKindPHOTOVEHICLE:
			doc.VehicleId = &r.vehicleID
		}
		switch k {
		case driverapi.DocumentRequestKindLICENCE, driverapi.DocumentRequestKindPSV, driverapi.DocumentRequestKindEVP, driverapi.DocumentRequestKindINSURANCE:
			doc.ExpiresOn = &expires
		}
		r.driver.do(t, http.MethodPost, "/documents", doc).expect(t, http.StatusCreated, nil)
	}
	r.driver.do(t, http.MethodPost, "/onboarding/submit", nil).expect(t, http.StatusOK, &me)
}

// uploads sends each photo of a paper straight to the store, as the app does (DRV-BR-11).
func (r *run) uploads(t *testing.T, kind driverapi.DocumentRequestKind) []openapi_types.UUID {
	t.Helper()
	var kinds driverapi.DocumentKinds
	r.driver.do(t, http.MethodGet, "/document-kinds", nil).expect(t, http.StatusOK, &kinds)
	i := slices.IndexFunc(kinds.Kinds, func(k driverapi.DocumentKind) bool { return k.Kind == string(kind) })
	if i < 0 {
		t.Fatalf("no %s in %+v", kind, kinds.Kinds)
	}
	var ids []openapi_types.UUID
	for _, page := range kinds.Kinds[i].Pages {
		photo := []byte("\xff\xd8 " + string(kind) + " " + page + " " + r.driverID)
		sum := sha256.Sum256(photo)
		req := driverapi.UploadRequest{Kind: driverapi.UploadRequestKind(kind), Page: driverapi.UploadRequestPage(page),
			SizeBytes: int64(len(photo)), Sha256: hex.EncodeToString(sum[:])}
		if kinds.Kinds[i].ForVehicle {
			v := uuid.MustParse(r.vehicleID)
			req.VehicleId = &v
		}
		var u driverapi.Upload
		r.driver.do(t, http.MethodPost, "/documents/uploads", req).expect(t, http.StatusCreated, &u)
		put, err := http.NewRequestWithContext(context.Background(), http.MethodPut, u.Url, bytes.NewReader(photo))
		if err != nil {
			t.Fatal(err)
		}
		for _, h := range u.Headers {
			put.Header.Set(h.Name, h.Value)
		}
		res, err := http.DefaultClient.Do(put)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("photo %s of %s: %s", page, kind, res.Status)
		}
		ids = append(ids, uuid.MustParse(u.UploadId))
	}
	return ids
}

func (r *run) opsApproves(t *testing.T) {
	cs1 := r.staff(t, "cs1")
	cs1.do(t, http.MethodGet, "/review-queue", nil).refused(t, http.StatusForbidden, "https://errors.ops-bff.rh/ROLE_REQUIRED")

	rev := r.staff(t, "reviewer")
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
		if doc.Kind == "MYKAD" {
			var ph opsapi.DocumentPhotos
			rev.do(t, http.MethodGet, "/documents/"+doc.DocumentId+"/photos", nil).expect(t, http.StatusOK, &ph)
			if len(ph.Photos) != 2 || ph.Photos[0].Page != "FRONT" {
				t.Fatalf("photos of the MyKad: %+v", ph)
			}
			r.audits = append(r.audits, ph.AuditId)
			res, err := http.Get(ph.Photos[0].Url)
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(res.Body)
			_ = res.Body.Close()
			if !strings.Contains(string(b), "MYKAD FRONT "+r.driverID) {
				t.Fatalf("the reviewer's photo is not the driver's: %s", res.Status)
			}
			cs1.do(t, http.MethodGet, "/documents/"+doc.DocumentId+"/photos", nil).
				refused(t, http.StatusForbidden, "https://errors.ops-bff.rh/ROLE_REQUIRED")
		}
		var out opsapi.ActionResult
		rev.do(t, http.MethodPost, "/documents/"+doc.DocumentId+"/review",
			opsapi.ReviewRequest{Approve: true, Note: "checked against the originals"}).expect(t, http.StatusOK, &out)
		r.audits = append(r.audits, out.AuditId)
	}
}

func (r *run) driverGoesOnline(t *testing.T) {
	var lesson driverapi.Training
	r.driver.do(t, http.MethodGet, "/training?lang=en", nil).expect(t, http.StatusOK, &lesson)
	answers := driverapi.TrainingRequest{Version: lesson.Version}
	for _, q := range lesson.Questions {
		answers.Answers = append(answers.Answers, driverapi.QuizAnswer{QuestionId: q.Id, OptionId: q.RightOptionId})
	}
	wrong := driverapi.TrainingRequest{Version: lesson.Version, Answers: answers.Answers[1:]}
	r.driver.do(t, http.MethodPost, "/training", wrong).refused(t, http.StatusConflict, "https://errors.driver-supply.rh/QUIZ_NOT_PASSED")
	r.driver.do(t, http.MethodPost, "/training", answers).expect(t, http.StatusOK, nil)
	var terms driverapi.Terms
	r.driver.do(t, http.MethodGet, "/terms", nil).expect(t, http.StatusOK, &terms)
	var me driverapi.Driver
	r.driver.do(t, http.MethodPost, "/terms", driverapi.TermsRequest{Version: terms.Version}).expect(t, http.StatusOK, &me)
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

	// A Myvi holds Just Go only, and says why not the others (SVC-FR-05). Every type may be
	// switched off, Just Go included (SVC-FR-06, decision S2), and on again.
	var st driverapi.DriverServiceTypes
	r.driver.do(t, http.MethodGet, "/service-types", nil).expect(t, http.StatusOK, &st)
	held := map[string]bool{}
	for _, x := range st.Types {
		held[x.Tier] = x.Held
		if !x.Held && len(x.Failing) == 0 {
			t.Fatalf("%s not held with no reason: %+v", x.Tier, x)
		}
	}
	if len(st.Types) != 3 || !held["car"] || held["car_plus"] || held["car_xl"] || st.Types[0].Name != "Just Go" || st.NextCheckAtMs == 0 {
		t.Fatalf("driver's service types: %+v", st)
	}
	if !st.Types[0].CanSwitchOff {
		t.Fatalf("Just Go cannot be switched off: %+v", st.Types[0])
	}
	for _, off := range []bool{true, false} {
		var sw driverapi.DriverServiceTypes
		r.driver.do(t, http.MethodPut, "/service-types/car", driverapi.ServiceTypeSwitch{Off: off}).expect(t, http.StatusOK, &sw)
		if sw.Types[0].SwitchedOff != off {
			t.Fatalf("switch Just Go off=%v: %+v", off, sw.Types[0])
		}
	}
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

	// The city's service types, in order (SVC-FR-01), found from the pickup.
	var cat riderapi.ServiceTypeCatalog
	r.rider.do(t, http.MethodGet, fmt.Sprintf("/service-types?lat=%f&lng=%f&lang=ms", r.pickup[0], r.pickup[1]), nil).
		expect(t, http.StatusOK, &cat)
	if cat.City != "KUL" || cat.DefaultTier != tier || len(cat.Types) != 3 || cat.Types[0].LeadPictureKey != "perodua-bezza" ||
		cat.Types[2].Name != "Standard | 6 Tempat Duduk" || len(cat.Types[1].Pictured) != 3 {
		t.Fatalf("service types: %+v", cat)
	}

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

// driverCancels is TRP-BR-07 across the services: a driver cancels after accepting, the trip
// searches again, and location hears that the driver left (trip TSD §5.2). Going offline shows
// it: while location still has the driver on the trip it only becomes pending.
func (r *run) driverCancels(t *testing.T) {
	var b riderapi.Booking
	r.book(t, r.pickup, r.dropoff, "CASH").expect(t, http.StatusCreated, &b)
	r.acceptOffer(t, b.TripId)
	r.driver.do(t, http.MethodPost, "/trips/"+b.TripId+"/cancel", driverapi.CancelRequest{Reason: "VEHICLE_ISSUE"},
		withKey(uuid.NewString())).expect(t, http.StatusOK, nil)
	var v riderapi.TripView
	r.rider.do(t, http.MethodGet, "/trips/"+b.TripId, nil).expect(t, http.StatusOK, &v)
	if v.State != "SEARCHING" {
		t.Fatalf("after the driver cancelled the trip is %s", v.State)
	}
	if err := eventually(context.Background(), 5*time.Second, func() error {
		var off driverapi.OnlineStatus
		r.driver.do(t, http.MethodPost, "/offline", nil).expect(t, http.StatusOK, &off)
		if off.Status != "OFFLINE" {
			return fmt.Errorf("the driver who left is %s", off.Status)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r.rider.do(t, http.MethodPost, "/trips/"+b.TripId+"/cancel", riderapi.CancelRequest{Reason: "CHANGED_MIND"},
		withKey(uuid.NewString())).expect(t, http.StatusOK, nil)
	var on driverapi.OnlineStatus
	r.driver.do(t, http.MethodPost, "/online", driverapi.OnlineRequest{VehicleId: r.vehicleID}).expect(t, http.StatusOK, &on)
	if on.Status != "ONLINE" {
		t.Fatalf("online again: %+v", on)
	}
	r.driverApp.report(r.pickup[0], r.pickup[1])
}

// placeNames is trip TSD §5.9: the rider and the driver read the same names, the offer says only the
// parts of town, and the driver can name where the car is for a call to 999.
func (r *run) placeNames(t *testing.T) {
	at := driverapi.PlaceAtRequest{Point: driverapi.LatLng{Lat: r.pickup[0], Lng: r.pickup[1]}}
	var near driverapi.PlaceAt
	r.driver.do(t, http.MethodPost, "/places/at", at).expect(t, http.StatusOK, &near)
	// Who the driver meets (identity TSD §5.9), and the rider's note (trip TSD §5.10).
	const name, note = "Kumari Nachiyar", "By the guardhouse, blue umbrella"
	var me riderapi.Me
	r.rider.do(t, http.MethodPut, "/me", riderapi.UpdateMeRequest{Name: " Kumari  Nachiyar "}, withKey(uuid.NewString())).expect(t, http.StatusOK, &me)
	if me.Name == nil || *me.Name != name {
		t.Fatalf("the name was kept as %v", me.Name)
	}
	r.names = append(r.names, name, note)
	var b riderapi.Booking
	r.book(t, r.pickup, r.dropoff, "CASH", note).expect(t, http.StatusCreated, &b)
	e := r.driverApp.await(t, "OfferCreated", func(e *devicev1.DeviceEnvelope) bool {
		var o devicev1.OfferCreated
		return proto.Unmarshal(e.GetPayload(), &o) == nil && o.GetTripId() == b.TripId
	}, 60*time.Second)
	var o devicev1.OfferCreated
	_ = proto.Unmarshal(e.GetPayload(), &o)
	var acc driverapi.Accepted
	r.driver.do(t, http.MethodPost, "/offers/"+o.GetOfferId()+"/accept", nil).expect(t, http.StatusOK, &acc)

	var v riderapi.TripView
	r.rider.do(t, http.MethodGet, "/trips/"+b.TripId, nil).expect(t, http.StatusOK, &v)
	var active driverapi.ActiveTrip
	r.driver.do(t, http.MethodGet, "/trips/active", nil).expect(t, http.StatusOK, &active)
	if active.Trip == nil {
		t.Fatal("the driver has no trip")
	}
	if active.Trip.RiderName == nil || *active.Trip.RiderName != name || active.Trip.Note == nil || *active.Trip.Note != note {
		t.Errorf("the driver meets %v with the note %v", active.Trip.RiderName, active.Trip.Note)
	}
	if near.Place == nil || v.PickupPlace == nil || active.Trip.PickupPlace == nil {
		// Possible only where OpenStreetMap knows nothing within 200 m.
		t.Fatalf("no name near the pickup: %v, rider %v, driver %v", near.Place, v.PickupPlace, active.Trip.PickupPlace)
	}
	if v.PickupPlace.Name != near.Place.Name || active.Trip.PickupPlace.Name != near.Place.Name {
		t.Errorf("the apps name the pickup differently: rider %q, driver %q, maps %q", v.PickupPlace.Name, active.Trip.PickupPlace.Name, near.Place.Name)
	}
	area := func(p *riderapi.TripPlace) string {
		if p == nil || p.Area == nil {
			return ""
		}
		return *p.Area
	}
	if o.GetPickupAreaName() != area(v.PickupPlace) || o.GetDropoffAreaName() != area(v.DropoffPlace) {
		t.Errorf("the offer says %q to %q, the trip %q to %q", o.GetPickupAreaName(), o.GetDropoffAreaName(), area(v.PickupPlace), area(v.DropoffPlace))
	}
	for _, p := range []*riderapi.TripPlace{v.PickupPlace, v.DropoffPlace} {
		if p != nil && len(p.Name) >= 8 { // a short one may be part of any word
			r.names = append(r.names, p.Name)
		}
	}
	var fee riderapi.CancelFee
	r.rider.do(t, http.MethodPost, "/trips/"+b.TripId+"/cancel", riderapi.CancelRequest{Reason: "CHANGED_MIND"},
		withKey(uuid.NewString())).expect(t, http.StatusOK, &fee)
}

// driverAsks is trip TSD §5.8 and TRP-BR-12: the driver waits at the pickup, both apps get the same
// clock with the price of a minute, and the rider whose driver asks them to cancel pays nothing.
func (r *run) driverAsks(t *testing.T) {
	var b riderapi.Booking
	r.book(t, r.pickup, r.dropoff, "CASH").expect(t, http.StatusCreated, &b)
	r.acceptOffer(t, b.TripId)
	var v riderapi.TripView
	r.rider.do(t, http.MethodGet, "/trips/"+b.TripId, nil).expect(t, http.StatusOK, &v)
	if v.Waiting != nil {
		t.Fatalf("a waiting clock on the way: %+v", v.Waiting)
	}
	r.driver.do(t, http.MethodPost, "/trips/"+b.TripId+"/arrived", nil).expect(t, http.StatusNoContent, nil)
	r.rider.do(t, http.MethodGet, "/trips/"+b.TripId, nil).expect(t, http.StatusOK, &v)
	var at driverapi.ActiveTrip
	r.driver.do(t, http.MethodGet, "/trips/active", nil).expect(t, http.StatusOK, &at)
	if v.Waiting == nil || at.Trip == nil || at.Trip.Waiting == nil {
		t.Fatalf("no waiting clock: rider %+v, driver %+v", v.Waiting, at.Trip)
	}
	rw, dw := v.Waiting, at.Trip.Waiting
	if age := time.Since(time.UnixMilli(rw.StartedAtMs)); age < -5*time.Second || age > time.Minute ||
		rw.PaidFromMs <= rw.StartedAtMs || rw.PerMinuteMinor == nil || *rw.PerMinuteMinor <= 0 ||
		dw.StartedAtMs != rw.StartedAtMs || dw.PaidFromMs != rw.PaidFromMs || dw.NoShowFromMs <= dw.PaidFromMs {
		t.Fatalf("waiting clock: rider %+v, driver %+v", rw, dw)
	}
	r.waitingRulesChange(t, b.TripId, *rw, *dw)
	var p riderapi.CancelFee
	r.rider.do(t, http.MethodGet, "/trips/"+b.TripId+"/cancel-preview", nil).expect(t, http.StatusOK, &p)
	if p.FreeReasons == nil || !slices.Contains(*p.FreeReasons, "DRIVER_ASKED") {
		t.Fatalf("cancel preview %+v", p)
	}
	var fee riderapi.CancelFee
	r.rider.do(t, http.MethodPost, "/trips/"+b.TripId+"/cancel", riderapi.CancelRequest{Reason: "DRIVER_ASKED", ShownFeeMinor: ptr(int64(0))},
		withKey(uuid.NewString())).expect(t, http.StatusOK, &fee)
	if fee.FeeMinor != 0 {
		t.Fatalf("the driver asked and the rider pays %d", fee.FeeMinor)
	}
	var seen opsapi.TripCase
	r.staff(t, "cs1").do(t, http.MethodGet, "/trips/"+b.TripId, nil).expect(t, http.StatusOK, &seen)
	if f := seen.Trip.ReviewFlags; f == nil || !slices.Contains(*f, "DRIVER_ASKED_TO_CANCEL") {
		t.Fatalf("staff do not see why the cancel was free: %+v", seen.Trip)
	}
}

// waitingRulesChange is trip TSD §8: two admins shorten the free waiting and give the airport its own
// while a driver waits. Both apps keep the clock the trip was booked with.
func (r *run) waitingRulesChange(t *testing.T, tripID string, rw riderapi.Waiting, dw driverapi.Waiting) {
	admin, admin2 := r.staff(t, "admin"), r.staff(t, "admin2")
	change := func(patch map[string]any) {
		t.Helper()
		var proposed, approved opsapi.ParamResult
		admin.do(t, http.MethodPost, "/params/trip/trip/proposals", opsapi.ParamProposal{Patch: patch, Note: "e2e: waiting rules"}).
			expect(t, http.StatusOK, &proposed)
		admin2.do(t, http.MethodPost, fmt.Sprintf("/params/trip/trip/versions/%d/approve", proposed.Set.Version),
			opsapi.ParamDecision{Note: "e2e: second pair of eyes"}).expect(t, http.StatusOK, &approved)
		r.audits = append(r.audits, proposed.AuditId, approved.AuditId)
		if approved.Set.State != opsapi.ACTIVE {
			t.Fatalf("approval: %+v", approved.Set)
		}
	}
	admin.do(t, http.MethodPost, "/params/trip/trip/proposals", opsapi.ParamProposal{
		Patch: map[string]any{"WaitingGrace": 3}, Note: "e2e: 3 without a unit"}).
		refused(t, http.StatusUnprocessableEntity, "https://errors.trip.rh/PARAMS_INVALID")
	// Whatever was set before is set again, also when a check below fails: a local stack has one database.
	var was opsapi.ParamSet
	admin.do(t, http.MethodGet, "/params/trip/trip/versions/0", nil).expect(t, http.StatusOK, &was)
	if was.Body == nil {
		t.Fatalf("active rules: %+v", was)
	}
	defer change(map[string]any{"WaitingGrace": (*was.Body)["WaitingGrace"], "WaitingRules": (*was.Body)["WaitingRules"]})
	change(map[string]any{"WaitingGrace": "1m",
		"WaitingRules": []any{map[string]any{"Zones": []string{"KUL-KLIA"}, "Grace": "10m", "NoShow": "15m"}}})
	var v riderapi.TripView
	r.rider.do(t, http.MethodGet, "/trips/"+tripID, nil).expect(t, http.StatusOK, &v)
	var at driverapi.ActiveTrip
	r.driver.do(t, http.MethodGet, "/trips/active", nil).expect(t, http.StatusOK, &at)
	if v.Waiting == nil || at.Trip == nil || at.Trip.Waiting == nil || v.Waiting.PaidFromMs != rw.PaidFromMs ||
		at.Trip.Waiting.PaidFromMs != dw.PaidFromMs || at.Trip.Waiting.NoShowFromMs != dw.NoShowFromMs {
		t.Fatalf("the change reached a driver who waits: rider %+v, driver %+v", v.Waiting, at.Trip)
	}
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
	if d := at.Trip.Driver; d.PictureKey == nil || *d.PictureKey != "perodua-myvi" || d.ColourCode == nil || *d.ColourCode != "SILVER" {
		t.Fatalf("the rider sees the car's picture: %+v", d)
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
	other.do(t, http.MethodGet, "/trips/"+r.tripID+"/route", nil).refused(t, http.StatusNotFound, "https://errors.trip.rh/TRIP_NOT_FOUND")
	other.do(t, http.MethodPost, "/trips/"+r.tripID+"/cancel", riderapi.CancelRequest{Reason: "CHANGED_MIND"}).
		refused(t, http.StatusNotFound, "https://errors.trip.rh/TRIP_NOT_FOUND")
}

func (r *run) driverCompletes(t *testing.T) {
	r.fare = r.drive(t, r.tripID, r.dropoff, true, func() {
		t.Run("both apps get the road to the drop-off", r.roadAhead)
		t.Run("a long stop asks both parties and NEED_HELP reaches the safety team", r.rideCheck)
	})
	var v riderapi.TripView
	r.rider.do(t, http.MethodGet, "/trips/"+r.tripID, nil).expect(t, http.StatusOK, &v)
	if v.State != "COMPLETED" || v.FinalFareMinor == nil || *v.FinalFareMinor != r.fare {
		t.Fatalf("rider sees %s, fare %v (driver saw %d)", v.State, v.FinalFareMinor, r.fare)
	}
	var a riderapi.LiveRouteAnswer
	r.rider.do(t, http.MethodGet, "/trips/"+r.tripID+"/route", nil).expect(t, http.StatusOK, &a)
	if a.Route != nil {
		t.Fatalf("a route after the trip: %+v", a.Route)
	}
}

// roadAhead is the live route of trip TSD §5.6: the rider and the driver see the same road, from
// the car to the drop-off.
func (r *run) roadAhead(t *testing.T) {
	var a riderapi.LiveRouteAnswer
	r.rider.do(t, http.MethodGet, "/trips/"+r.tripID+"/route", nil).expect(t, http.StatusOK, &a)
	var b driverapi.LiveRouteAnswer
	r.driver.do(t, http.MethodGet, "/trips/"+r.tripID+"/route", nil).expect(t, http.StatusOK, &b)
	if a.Route == nil || b.Route == nil || a.Route.Polyline != b.Route.Polyline || a.Route.Leg != "TO_DROPOFF" ||
		a.Route.DistanceM <= 0 || a.Route.DurationS <= 0 || len(a.Route.Traffic) != 0 {
		t.Fatalf("rider %+v, driver %+v", a.Route, b.Route)
	}
	line, err := geo.DecodePolyline(a.Route.Polyline, 6)
	if err != nil || len(line) < 2 {
		t.Fatalf("line of %d points: %v", len(line), err)
	}
	car := *r.driverApp.pos.Load()
	if d := geo.Distance(line[0], geo.Point{Lat: car[0], Lng: car[1]}); d > 50 {
		t.Fatalf("the line starts %.0f m from the car", d)
	}
	if d := geo.Distance(line[len(line)-1], geo.Point{Lat: r.dropoff[0], Lng: r.dropoff[1]}); d > 50 {
		t.Fatalf("the line ends %.0f m from the drop-off", d)
	}
	// Navigation (trip TSD §5.7): the same road from the phone's own position, for the driver
	// only. Its turns, when turns_enabled is on, end with the arrival.
	var n driverapi.Navigation
	at := map[string]any{"position": map[string]float64{"lat": car[0], "lng": car[1]}, "accuracy_m": 6}
	r.driver.do(t, http.MethodPost, "/trips/"+r.tripID+"/navigation", at).expect(t, http.StatusOK, &n)
	if n.Route == nil || n.Route.Leg != "TO_DROPOFF" || n.Route.DistanceM <= 0 || n.Turns == nil {
		t.Fatalf("navigation %+v", n)
	}
	if k := len(*n.Turns); k > 0 && !strings.HasPrefix((*n.Turns)[k-1].Kind, "ARRIVE") {
		t.Fatalf("the last turn is %+v", (*n.Turns)[k-1])
	}
}

// drive takes an assigned trip through arrival and start to the drop-off and completes it
// there with the last point the gateway took; it returns the final fare. onRoad follows the
// road route from maps, so the trace map-matches and the fare is from the matched distance;
// otherwise it drives a straight line. started, when set, runs once the ride has started,
// with the driver standing at the pickup.
func (r *run) drive(t *testing.T, tripID string, to [2]float64, onRoad bool, started func()) int64 {
	t.Helper()
	r.driver.do(t, http.MethodPost, "/trips/"+tripID+"/arrived", nil).expect(t, http.StatusNoContent, nil)
	r.driver.do(t, http.MethodPost, "/trips/"+tripID+"/start", driverapi.StartRequest{}).expect(t, http.StatusNoContent, nil)
	if started != nil {
		started()
	}
	cur := *r.driverApp.pos.Load()
	path := []geo.Point{{Lat: cur[0], Lng: cur[1]}}
	if onRoad {
		path = append(path, roadRoute(t, cur, to)...)
	}
	path = append(path, geo.Point{Lat: to[0], Lng: to[1]})
	// At a believable speed: location takes a jump faster than 200 km/h for a spoofed position
	// and keeps the driver out of dispatch for ten minutes. 20 m a report is at most ~150 km/h.
	for _, p := range geo.Densify(path, 20)[1:] {
		r.driverApp.moveTo(p.Lat, p.Lng)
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
func (r *run) book(t *testing.T, from, to [2]float64, method string, note ...string) result {
	t.Helper()
	tiers := []riderapi.Tier{tier}
	var q riderapi.Quotes
	r.rider.do(t, http.MethodPost, "/quotes", riderapi.QuoteRequest{Tiers: &tiers,
		Pickup: riderapi.LatLng{Lat: from[0], Lng: from[1]}, Dropoff: riderapi.LatLng{Lat: to[0], Lng: to[1]}}).
		expect(t, http.StatusOK, &q)
	if len(q.Offers) == 0 {
		t.Fatalf("no quote: %+v", q)
	}
	b := riderapi.BookRequest{QuoteId: q.Offers[0].QuoteId, SignedQuote: q.Offers[0].SignedQuote, PaymentMethodId: method}
	if len(note) > 0 {
		b.Note = &note[0]
	}
	return r.rider.do(t, http.MethodPost, "/trips", b, withKey(uuid.NewString()))
}

// unpaidBlocks is PAY-FR-04 and PAY-BR-05 across the services: a second ride on a card that
// authorises but declines every capture ends UNPAID once the schedule runs out; payments
// blocks the rider, trip refuses the next booking, and paying with the good card settles
// the trip and lifts the block.
// checkout pays the rider's balance on the provider's hosted page and reads it back.
func (r *run) checkout(t *testing.T, method, bank string) riderapi.Checkout {
	t.Helper()
	var c riderapi.Checkout
	r.rider.do(t, http.MethodPost, "/outstanding/checkout", riderapi.CheckoutRequest{Method: riderapi.CheckoutRequestMethod(method)},
		withKey(uuid.NewString())).expect(t, http.StatusCreated, &c)
	if c.State != "OPEN" || c.Url == nil {
		t.Fatalf("checkout: %+v", c)
	}
	res, err := plain.PostForm(*c.Url, url.Values{"bank": {bank}, "action": {"pay"}})
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("checkout page: %s", res.Status)
	}
	var got riderapi.Checkout
	r.rider.do(t, http.MethodGet, "/checkouts/"+c.CheckoutId, nil).expect(t, http.StatusOK, &got)
	return got
}

func (r *run) unpaidBlocks(t *testing.T) {
	broke := r.addCard(t, "4000000000009995")
	r.dropoff2 = [2]float64{round6(r.dropoff[0] + 0.0006), round6(r.dropoff[1] - 0.0006)}
	var b riderapi.Booking
	r.book(t, r.dropoff, r.dropoff2, broke).expect(t, http.StatusCreated, &b)
	r.acceptOffer(t, b.TripId)
	fare := r.drive(t, b.TripId, r.dropoff2, false, nil)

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

	// PAY-BR-32 (slice E4a): FPX at a bank that declines leaves the balance owed; DuitNow
	// pays it. Paying with a saved card is the integration tests'.
	declined := r.checkout(t, "FPX", "TESTFAIL")
	if declined.State != "FAILED" || declined.AmountMinor != fare {
		t.Fatalf("FPX at a declining bank: %+v", declined)
	}
	r.rider.do(t, http.MethodGet, "/outstanding", nil).expect(t, http.StatusOK, &o)
	if !o.Blocked {
		t.Fatal("a declined checkout lifted the block")
	}
	if paid := r.checkout(t, "DUITNOW", ""); paid.State != "PAID" || paid.AmountMinor != fare {
		t.Fatalf("pay outstanding %d by DuitNow: %+v", fare, paid)
	}
	r.rider.do(t, http.MethodGet, "/trips/"+b.TripId+"/payment", nil).expect(t, http.StatusOK, &p)
	if p.Status != "SETTLED" {
		t.Fatalf("trip payment after paying: %s", p.Status)
	}
	// PAY-BR-06: it is refunded like any other trip, back to what paid the balance.
	var f riderapi.Refund
	r.rider.do(t, http.MethodPost, "/trips/"+b.TripId+"/refund-requests", riderapi.RefundRequest{Reason: "APP_ERROR"}).
		expect(t, http.StatusOK, &f)
	part := int64(100)
	r.staff(t, "cs1").do(t, http.MethodPost, "/refunds/"+f.RefundId+"/review",
		opsapi.RefundReview{Decision: opsapi.APPROVE, AmountMinor: &part}).expect(t, http.StatusOK, nil)
	if err := eventually(context.Background(), 20*time.Second, func() error {
		r.rider.do(t, http.MethodGet, "/refunds/"+f.RefundId, nil).expect(t, http.StatusOK, &f)
		if f.State != "PAID" {
			return fmt.Errorf("refund %s", f.State)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if f.PaymentMethod == nil || *f.PaymentMethod != "DUITNOW" || f.Destination == nil || *f.Destination != "ORIGINAL_METHOD" {
		t.Fatalf("refund of a trip paid by DuitNow: %+v", f)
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

// theDefaultCard (PAY-BR-35): the rider's second card becomes the default, and the first is it again when the second goes.
// It adds no card: a third one would ask for 3-D Secure (SAF-BR-06).
func (r *run) theDefaultCard(t *testing.T) {
	var ms riderapi.PaymentMethods
	list := func(want int) []riderapi.PaymentMethod {
		t.Helper()
		r.rider.do(t, http.MethodGet, "/payment-methods", nil).expect(t, http.StatusOK, &ms)
		if len(ms.Methods) != want || !ms.Methods[0].IsDefault || want == 2 && ms.Methods[1].IsDefault {
			t.Fatalf("want %d cards, the first the default: %+v", want, ms.Methods)
		}
		return ms.Methods
	}
	second := list(2)[1].MethodId
	r.rider.do(t, http.MethodPut, "/payment-methods/"+second+"/default", nil).expect(t, http.StatusNoContent, nil)
	if got := list(2)[0].MethodId; got != second {
		t.Fatalf("the default is %s, want %s", got, second)
	}
	r.rider.do(t, http.MethodDelete, "/payment-methods/"+second, nil).expect(t, http.StatusNoContent, nil)
	if got := list(1)[0].MethodId; got != r.cardID {
		t.Fatalf("after the default went it is %s, want %s", got, r.cardID)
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
	if u, err := url.Parse(cs.RedirectUrl); err == nil && r.pspBase == "" {
		r.pspBase = u.Scheme + "://" + u.Host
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

// refunded: the rider asks for a refund on a driver-liable reason, it waits for an agent
// (PAY-BR-14), the requester cannot review their own, a CS L1 agent approves part of it
// within their limit, the refund workflow pays it back to the card, and the driver's
// payable drops by the refund less the commission on it (PAY-BR-15).
func (r *run) refunded(t *testing.T) {
	var before driverapi.Balance
	r.driver.do(t, http.MethodGet, "/balance", nil).expect(t, http.StatusOK, &before)

	var reasons riderapi.RefundReasons
	r.rider.do(t, http.MethodGet, "/refund-reasons", nil).expect(t, http.StatusOK, &reasons)
	if !slices.ContainsFunc(reasons.Reasons, func(x struct {
		Code       string  `json:"code"`
		FareReview *string `json:"fare_review,omitempty"`
	}) bool {
		return x.Code == "ROUTE_DETOUR"
	}) {
		t.Fatalf("reasons: %+v", reasons)
	}
	var f riderapi.Refund
	r.rider.do(t, http.MethodPost, "/trips/"+r.tripID+"/refund-requests",
		riderapi.RefundRequest{Reason: "ROUTE_DETOUR"}).expect(t, http.StatusOK, &f)
	if f.State != "IN_REVIEW" || f.AmountMinor != r.fare {
		t.Fatalf("request: %+v", f)
	}
	r.rider.do(t, http.MethodPost, "/trips/"+r.tripID+"/refund-requests", riderapi.RefundRequest{Reason: "APP_ERROR"}).
		refused(t, http.StatusConflict, "https://errors.payments.rh/REFUND_ALREADY_OPEN")

	var queue opsapi.RefundList
	cs1 := r.staff(t, "cs1")
	cs1.do(t, http.MethodGet, "/refunds/queue", nil).expect(t, http.StatusOK, &queue)
	if !slices.ContainsFunc(queue.Refunds, func(x opsapi.Refund) bool { return x.RefundId == f.RefundId }) {
		t.Fatalf("not queued: %+v", queue)
	}
	r.staff(t, "safety").do(t, http.MethodGet, "/refunds/queue", nil).
		refused(t, http.StatusForbidden, "https://errors.ops-bff.rh/ROLE_REQUIRED")
	amount := int64(500)
	var out opsapi.Refund
	cs1.do(t, http.MethodPost, "/refunds/"+f.RefundId+"/review",
		opsapi.RefundReview{Decision: opsapi.APPROVE, AmountMinor: &amount}).expect(t, http.StatusOK, &out)
	if out.State != "APPROVED" || out.Destination == nil || *out.Destination != "ORIGINAL_METHOD" {
		t.Fatalf("review: %+v", out)
	}
	if err := eventually(context.Background(), 20*time.Second, func() error {
		r.rider.do(t, http.MethodGet, "/refunds/"+f.RefundId, nil).expect(t, http.StatusOK, &f)
		if f.State != "PAID" {
			return fmt.Errorf("refund %s", f.State)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var after driverapi.Balance
	if err := eventually(context.Background(), 15*time.Second, func() error {
		r.driver.do(t, http.MethodGet, "/balance", nil).expect(t, http.StatusOK, &after)
		if after.PayableMinor == before.PayableMinor {
			return errors.New("refund not posted")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if drop := before.PayableMinor - after.PayableMinor; drop <= 0 || drop > amount {
		t.Fatalf("driver payable %d → %d for a %d refund", before.PayableMinor, after.PayableMinor, amount)
	}
}

func (r *run) opsEnforces(t *testing.T) {
	enf := opsapi.EnforcementRequest{ReasonCode: "SAFETY_REPORT", EvidenceCategory: "RIDER_REPORT", Note: "rider safety report"}
	r.staff(t, "cs2").do(t, http.MethodPost, "/drivers/"+r.driverID+"/suspend", enf).
		refused(t, http.StatusForbidden, "https://errors.ops-bff.rh/ROLE_REQUIRED")

	safety := r.staff(t, "safety")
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

	// Stopped again, the driver asks for a review, and the safety lead agrees (DRV-BR-13).
	enf.ReasonCode, enf.EvidenceCategory, enf.CaseId = "CANCELLATIONS", "TRIP_RECORDS", nil
	safety.do(t, http.MethodPost, "/drivers/"+r.driverID+"/suspend", enf).expect(t, http.StatusOK, &res)
	r.audits = append(r.audits, res.AuditId)
	words := appealWords
	r.driver.do(t, http.MethodPost, "/appeals", driverapi.AppealRequest{ActionId: uuid.MustParse(*res.ActionId), Text: &words}).
		expect(t, http.StatusCreated, &me)
	if me.OpenActions == nil || len(*me.OpenActions) != 1 || (*me.OpenActions)[0].Appeal == nil || (*me.OpenActions)[0].Appeal.State != "OPEN" ||
		*(*me.OpenActions)[0].ReasonCode != "CANCELLATIONS" {
		t.Fatalf("the driver does not see the reason and the appeal: %+v", me.OpenActions)
	}
	safety.do(t, http.MethodGet, "/appeals", nil).refused(t, http.StatusForbidden, "https://errors.ops-bff.rh/ROLE_REQUIRED")
	lead := r.staff(t, "safetylead")
	var queue opsapi.Appeals
	lead.do(t, http.MethodGet, "/appeals?limit=200", nil).expect(t, http.StatusOK, &queue)
	i := slices.IndexFunc(queue.Appeals, func(a opsapi.Appeal) bool { return a.ActionId == *res.ActionId })
	if i < 0 || queue.Appeals[i].Text == nil || *queue.Appeals[i].Text != words {
		t.Fatalf("the appeal is not in the queue as written: %+v", queue.Appeals)
	}
	lead.do(t, http.MethodPost, "/appeals/"+queue.Appeals[i].AppealId+"/decide", opsapi.AppealDecision{Uphold: true, Note: "the riders did not come"}).
		expect(t, http.StatusOK, &res)
	r.audits = append(r.audits, res.AuditId)
	if res.DriverStatus == nil || *res.DriverStatus != "ACTIVE" {
		t.Fatalf("upheld: %+v", res)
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

// roadRoute is Valhalla's driving route between two points, as the path a driver follows:
// the same road network maps routes and matches on.
func roadRoute(t *testing.T, from, to [2]float64) []geo.Point {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rt, err := valhalla.NewClient(st.env["MAPS_VALHALLA_URL"], 1).Route(ctx,
		[]geo.Point{{Lat: from[0], Lng: from[1]}, {Lat: to[0], Lng: to[1]}}, "auto", time.Time{})
	if err != nil || len(rt.Shape) < 2 {
		t.Fatalf("route: %v", err)
	}
	return rt.Shape
}

// callersChecked calls trip as services and people it does not allow (ADR-0017): maps,
// which never calls trip; driver-bff with forged staff metadata; and a plaintext client.
func (r *run) callersChecked(t *testing.T) {
	dir := filepath.Join(st.root, st.env["MESH_CERT_DIR"])
	tripAddr := "localhost" + st.env["TRIP_GRPC_ADDR"]
	call := func(as string, md ...string) error {
		m, err := grpcx.NewMesh(dir, as, false)
		if err != nil {
			t.Fatal(err)
		}
		grpcx.UseMesh(m)
		defer grpcx.UseMesh(nil)
		cc, err := grpcx.Dial(tripAddr, grpcx.ClientOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer cc.Close()
		ctx := metadata.AppendToOutgoingContext(context.Background(), md...)
		_, err = tripv1.NewTripServiceClient(cc).GetTrip(ctx, &tripv1.GetTripRequest{TripId: r.tripID})
		return err
	}
	if err := call(rpcpolicy.Maps); status.Code(err) != codes.PermissionDenied {
		t.Errorf("maps reading a trip: %v", err)
	}
	if err := call(rpcpolicy.DriverBFF, "x-staff-id", "s1", "x-staff-roles", "cs_l1"); status.Code(err) != codes.PermissionDenied {
		t.Errorf("driver-bff posing as staff: %v", err)
	}
	cc, err := grpc.NewClient(tripAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer cc.Close()
	if _, err := tripv1.NewTripServiceClient(cc).GetTrip(context.Background(), &tripv1.GetTripRequest{TripId: r.tripID}); status.Code(err) != codes.Unavailable {
		t.Errorf("plaintext call: %v", err)
	}
}

// voucherRefund is PAY-BR-18 across the services: a four-eyes change lets card trips be
// refunded as a voucher (PAY-P-12), a CS agent asks on the rider's behalf, a second agent
// approves it to a voucher, pricing issues it from payments' Refunded, and the rider's next
// quote takes it off the total.
func (r *run) voucherRefund(t *testing.T) {
	admin, admin2 := r.staff(t, "admin"), r.staff(t, "admin2")
	var proposed opsapi.ParamResult
	admin.do(t, http.MethodPost, "/params/payments/payments/proposals", opsapi.ParamProposal{
		Patch: map[string]any{"Refunds": map[string]any{"Destinations": map[string]any{"Default": map[string]any{
			"CARD": []string{"ORIGINAL_METHOD", "VOUCHER"}}}}}, Note: "e2e: card refunds may be vouchers"}).
		expect(t, http.StatusOK, &proposed)
	r.audits = append(r.audits, proposed.AuditId)
	var approved opsapi.ParamResult
	admin2.do(t, http.MethodPost, fmt.Sprintf("/params/payments/payments/versions/%d/approve", proposed.Set.Version),
		opsapi.ParamDecision{Note: "e2e: second pair of eyes"}).expect(t, http.StatusOK, &approved)
	r.audits = append(r.audits, approved.AuditId)
	if approved.Set.State != opsapi.ACTIVE {
		t.Fatalf("approval: %+v", approved.Set)
	}

	var f opsapi.Refund // what the earlier refund left
	r.staff(t, "cs1").do(t, http.MethodPost, "/trips/"+r.tripID+"/refunds",
		opsapi.AgentRefundRequest{Reason: "PRICING_ERROR"}).expect(t, http.StatusOK, &f)
	amount := f.AmountMinor
	dest, liable := opsapi.VOUCHER, opsapi.GOODWILL
	var out opsapi.Refund
	r.staff(t, "cs2").do(t, http.MethodPost, "/refunds/"+f.RefundId+"/review", opsapi.RefundReview{
		Decision: opsapi.APPROVE, Destination: &dest, LiableParty: &liable}).expect(t, http.StatusOK, &out)
	if out.State != "PAID" || out.Destination == nil || *out.Destination != "VOUCHER" || amount <= 0 {
		t.Fatalf("review: %+v", out)
	}
	r.voucherRefundID = f.RefundId

	var vs riderapi.VoucherList
	if err := eventually(context.Background(), 20*time.Second, func() error {
		r.rider.do(t, http.MethodGet, "/me/vouchers", nil).expect(t, http.StatusOK, &vs)
		if !slices.ContainsFunc(vs.Vouchers, func(v riderapi.Voucher) bool { return v.State == "ISSUED" && v.AmountMinor == amount }) {
			return fmt.Errorf("vouchers %+v", vs.Vouchers)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	tiers := []riderapi.Tier{tier}
	var q riderapi.Quotes
	r.rider.do(t, http.MethodPost, "/quotes", riderapi.QuoteRequest{Tiers: &tiers,
		Pickup: riderapi.LatLng{Lat: r.pickup[0], Lng: r.pickup[1]}, Dropoff: riderapi.LatLng{Lat: r.dropoff[0], Lng: r.dropoff[1]}}).
		expect(t, http.StatusOK, &q)
	// At most the voucher, in whole RM 0.10.
	if len(q.Offers) == 0 || q.Offers[0].VoucherMinor == nil || *q.Offers[0].VoucherMinor > amount ||
		*q.Offers[0].VoucherMinor < amount/10*10 && q.Offers[0].TotalMinor > 0 {
		t.Fatalf("quote without the voucher: %+v", q.Offers)
	}
}

// receipt is PAY-FR-09: rider-bff composes the completed trip's receipt from trip and
// payments; its lines add up to what the rider paid and it lists the refunds paid so far.
// rides: the first trip is in the list with its price (RID-BR-06).
func (r *run) rides(t *testing.T) {
	var ps riderapi.PastTrips
	r.rider.do(t, http.MethodGet, "/trips", nil).expect(t, http.StatusOK, &ps)
	for _, p := range ps.Trips {
		if p.TripId == r.tripID {
			if p.State != "COMPLETED" || p.FinalFareMinor == nil || p.EndedAtMs < p.CreatedAtMs {
				t.Fatalf("ride: %+v", p)
			}
			return
		}
	}
	t.Fatalf("the ride is not among %d", len(ps.Trips))
}

func (r *run) receipt(t *testing.T) {
	var rc riderapi.Receipt
	r.rider.do(t, http.MethodGet, "/trips/"+r.tripID+"/receipt", nil).expect(t, http.StatusOK, &rc)
	var sum, paid int64
	for _, l := range rc.Lines {
		sum += l.AmountMinor
	}
	for _, f := range rc.Refunds {
		if f.State == "PAID" {
			paid += f.AmountMinor
		}
	}
	if rc.PaymentMethod != "CARD" || rc.TotalMinor <= 0 || sum != rc.TotalMinor || len(rc.Refunds) < 2 ||
		rc.RefundedMinor != paid || paid > rc.TotalMinor {
		t.Fatalf("receipt: %+v", rc)
	}
}

// paramsFourEyes changes a dispatch parameter through ops-bff (ADR-0018): city ops may
// read but not propose, the proposer cannot approve their own four-eyes change, and a
// second admin's approval activates it in the service.
func (r *run) paramsFourEyes(t *testing.T) {
	cityops, admin, admin2 := r.staff(t, "cityops"), r.staff(t, "admin"), r.staff(t, "admin2")
	var list opsapi.ParamSetList
	cityops.do(t, http.MethodGet, "/params/dispatch", nil).expect(t, http.StatusOK, &list)
	if len(list.Sets) == 0 || list.Sets[0].Name != "dispatch" {
		t.Fatalf("sets: %+v", list)
	}
	// Identity's sign-in limits are a four-eyes set too.
	var ids opsapi.ParamSetList
	cityops.do(t, http.MethodGet, "/params/identity", nil).expect(t, http.StatusOK, &ids)
	if len(ids.Sets) == 0 || ids.Sets[0].Name != "identity" || !ids.Sets[0].FourEyes {
		t.Fatalf("identity sets: %+v", ids)
	}
	admin.do(t, http.MethodPost, "/params/identity/identity/proposals", opsapi.ParamProposal{
		Patch: map[string]any{"AccessTTL": "2h"}, Note: "e2e: tokens longer than revocation covers"}).
		refused(t, http.StatusUnprocessableEntity, "https://errors.identity.rh/PARAMS_INVALID")
	proposal := opsapi.ParamProposal{Patch: map[string]any{"RetryEmpty": "6s"}, Note: "e2e: retry empty searches later"}
	cityops.do(t, http.MethodPost, "/params/dispatch/dispatch/proposals", proposal).
		refused(t, http.StatusForbidden, "https://errors.ops-bff.rh/ROLE_REQUIRED")
	admin.do(t, http.MethodPost, "/params/dispatch/dispatch/proposals", opsapi.ParamProposal{
		Patch: map[string]any{"Countdown": "1h"}, Note: "e2e: an invalid set"}).
		refused(t, http.StatusUnprocessableEntity, "https://errors.dispatch.rh/PARAMS_INVALID")

	var proposed opsapi.ParamResult
	admin.do(t, http.MethodPost, "/params/dispatch/dispatch/proposals", proposal).expect(t, http.StatusOK, &proposed)
	r.audits = append(r.audits, proposed.AuditId)
	v := proposed.Set.Version
	if proposed.Set.State != opsapi.PENDINGAPPROVAL || !proposed.Set.FourEyes {
		t.Fatalf("proposal: %+v", proposed.Set)
	}
	path := fmt.Sprintf("/params/dispatch/dispatch/versions/%d", v)
	admin.do(t, http.MethodPost, path+"/approve", opsapi.ParamDecision{Note: "approving my own"}).
		refused(t, http.StatusForbidden, "https://errors.dispatch.rh/PARAMS_FOUR_EYES_REQUIRED")
	var approved opsapi.ParamResult
	admin2.do(t, http.MethodPost, path+"/approve", opsapi.ParamDecision{Note: "e2e: second pair of eyes"}).
		expect(t, http.StatusOK, &approved)
	r.audits = append(r.audits, approved.AuditId)
	if approved.Set.State != opsapi.ACTIVE || approved.Set.VersionRef != fmt.Sprintf("dispatch@/v%d", v) {
		t.Fatalf("approval: %+v", approved.Set)
	}
	var active opsapi.ParamSet
	cityops.do(t, http.MethodGet, "/params/dispatch/dispatch/versions/0", nil).expect(t, http.StatusOK, &active)
	if active.Version != v || active.Body == nil || (*active.Body)["RetryEmpty"] != float64(6*time.Second) {
		t.Fatalf("active: %+v", active)
	}
}

// sharedTrip reads the public share page's data: no token, as a browser would.
func sharedTrip(t *testing.T, token string) (riderapi.SharedTrip, int) {
	t.Helper()
	res, err := http.Get("http://localhost:8100/v1/s/" + token)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	var v riderapi.SharedTrip
	if res.StatusCode == http.StatusOK {
		if err := json.NewDecoder(res.Body).Decode(&v); err != nil {
			t.Fatal(err)
		}
		if cc := res.Header.Get("Cache-Control"); cc != "no-store" {
			t.Fatalf("share page Cache-Control %q", cc)
		}
	}
	return v, res.StatusCode
}

// riderShares is SAF-FR-04: the page shows the driver and car, nothing of the rider, and a new
// link replaces the old one.
func (r *run) riderShares(t *testing.T) {
	var first, link riderapi.ShareLink
	r.rider.do(t, http.MethodPost, "/trips/"+r.tripID+"/share-link", nil).expect(t, http.StatusOK, &first)
	r.rider.do(t, http.MethodPost, "/trips/"+r.tripID+"/share-link", nil).expect(t, http.StatusOK, &link)
	if _, st := sharedTrip(t, first.Token); st != http.StatusNotFound {
		t.Fatalf("the replaced link answers %d", st)
	}
	v, st := sharedTrip(t, link.Token)
	if st != http.StatusOK || v.State != "DRIVER_ASSIGNED" || v.DriverFirstName == nil || v.Plate == nil || v.ExpiresAtMs != nil {
		t.Fatalf("share page %d %+v", st, v)
	}
	if v.ArrivesAtMs == nil || *v.ArrivesAtMs < time.Now().Add(-time.Minute).UnixMilli() {
		t.Fatalf("share page without an arrival time: %+v", v)
	}
	res, err := http.Get("http://localhost:8100/s/" + link.Token)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/html") {
		t.Fatalf("the shared link opens no page: %d", res.StatusCode)
	}
	r.shareToken = link.Token
}

// sosCase is SAF-FR-03, SAF-BR-10 and SAF-BR-12 across the services: a rider's SOS opens a P1
// case and holds the driver; an agent acknowledges it but cannot close it; the safety lead
// clears the hold and resolves it. The share link has expired with the trip meanwhile.
// reportsAndBlocks is SAF-FR-07..09 and SAF-BR-11/14/15 across the services: the rider's report
// becomes a P3 case, a more serious second report raises it to P2 and holds the driver until
// the lead clears it; the driver can report too; a lost item closes only RETURNED or
// NOT_RETURNED; the lead logs a police request; and once the rider blocks the driver, dispatch
// filters them out of the rider's next search.
func (r *run) reportsAndBlocks(t *testing.T) {
	ctx := context.Background()
	agent, lead := r.staff(t, "safety"), r.staff(t, "safetylead")
	driverIs := func(want string) {
		t.Helper()
		if err := eventually(ctx, 15*time.Second, func() error {
			var me driverapi.Driver
			r.driver.do(t, http.MethodGet, "/me", nil).expect(t, http.StatusOK, &me)
			if me.Status != want {
				return fmt.Errorf("driver is %s, want %s", me.Status, want)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}

	var first, second riderapi.CaseRef
	r.rider.do(t, http.MethodPost, "/trips/"+r.tripID+"/safety-report", riderapi.SafetyReport{
		Category: riderapi.SafetyReportCategoryDANGEROUSDRIVING, Text: ptr("e2e: ran a red light")}, withKey(uuid.NewString())).expect(t, http.StatusOK, &first)
	var d opsapi.SafetyCaseDetail
	agent.do(t, http.MethodGet, "/safety/cases/"+first.CaseId, nil).expect(t, http.StatusOK, &d)
	if d.Case.Kind != "SAFETY_REPORT" || d.Case.Priority != 3 || len(d.Flags) != 0 {
		t.Fatalf("P3 report: %+v %+v", d.Case, d.Flags)
	}
	r.rider.do(t, http.MethodPost, "/trips/"+r.tripID+"/safety-report", riderapi.SafetyReport{
		Category: riderapi.SafetyReportCategorySEXUALMISCONDUCT, Text: ptr("e2e: and more")}, withKey(uuid.NewString())).expect(t, http.StatusOK, &second)
	agent.do(t, http.MethodGet, "/safety/cases/"+first.CaseId, nil).expect(t, http.StatusOK, &d)
	if second.CaseId != first.CaseId || d.Case.Priority != 2 || len(d.Flags) != 1 {
		t.Fatalf("raised report: %s %+v %+v", second.CaseId, d.Case, d.Flags)
	}
	driverIs("SUSPENDED")
	var c opsapi.SafetyCase
	lead.do(t, http.MethodPost, "/safety/flags/"+d.Flags[0].FlagId+"/clear", opsapi.SafetyClear{Reason: "CALLED_BOTH"}).
		expect(t, http.StatusOK, &c)
	driverIs("ACTIVE")

	var dr driverapi.CaseRef
	r.driver.do(t, http.MethodPost, "/trips/"+r.tripID+"/safety-report", driverapi.SafetyReport{
		Category: driverapi.SafetyReportCategoryOTHER}, withKey(uuid.NewString())).expect(t, http.StatusOK, &dr)
	if dr.CaseId == first.CaseId {
		t.Fatal("the driver's report joined the rider's case")
	}

	var lost riderapi.CaseRef
	r.rider.do(t, http.MethodPost, "/trips/"+r.tripID+"/lost-item", riderapi.LostItem{Description: "e2e: black umbrella"},
		withKey(uuid.NewString())).expect(t, http.StatusOK, &lost)
	agent.do(t, http.MethodPost, "/safety/cases/"+lost.CaseId+"/resolve", opsapi.SafetyResolve{ResolutionCode: "NO_ISSUE"}).
		refused(t, http.StatusUnprocessableEntity, "https://errors.ops-bff.rh/INVALID_REQUEST")
	agent.do(t, http.MethodPost, "/safety/cases/"+lost.CaseId+"/resolve", opsapi.SafetyResolve{ResolutionCode: "RETURNED"}).
		expect(t, http.StatusOK, &c)

	caseID, err := uuid.Parse(first.CaseId)
	if err != nil {
		t.Fatal(err)
	}
	agent.do(t, http.MethodPost, "/safety/data-requests", opsapi.DataRequestInput{Authority: "PDRM", Reference: "e2e-1",
		Scope: "trip trace"}).refused(t, http.StatusForbidden, "https://errors.ops-bff.rh/ROLE_REQUIRED")
	var req opsapi.DataRequest
	lead.do(t, http.MethodPost, "/safety/data-requests", opsapi.DataRequestInput{Authority: "PDRM", Reference: "e2e-1",
		Scope: "trip trace and the report", CaseId: &caseID}).expect(t, http.StatusOK, &req)
	lead.do(t, http.MethodPost, "/safety/data-requests/"+req.RequestId+"/disclosed", nil).expect(t, http.StatusOK, &req)
	if req.DisclosedAtMs == nil || req.ApprovedBy == "" {
		t.Fatalf("disclosure: %+v", req)
	}

	// The rider blocks the driver; dispatch's next search for the rider filters them.
	r.rider.do(t, http.MethodPost, "/trips/"+r.tripID+"/block-driver", nil, withKey(uuid.NewString())).
		expect(t, http.StatusNoContent, nil)
	r.driver.do(t, http.MethodPost, "/online", driverapi.OnlineRequest{VehicleId: r.vehicleID}).expect(t, http.StatusOK, nil)
	at := *r.driverApp.pos.Load()
	var b riderapi.Booking
	r.book(t, at, r.dropoff, r.cardID).expect(t, http.StatusCreated, &b)
	defer r.rider.do(t, http.MethodPost, "/trips/"+b.TripId+"/cancel", riderapi.CancelRequest{Reason: "CHANGED_MIND"},
		withKey(uuid.NewString())).expect(t, http.StatusOK, nil)
	if err := eventually(ctx, 20*time.Second, func() error { return r.searchFiltered(t, b.TripId, "BLOCKED") }); err != nil {
		t.Fatal(err)
	}
}

// mockLocation is SAF-BR-01 (trust-safety TSD §13.10): pings marked mock open a FRAUD case
// and suspend the driver, who cannot go online; the safety lead clears the flag and the driver
// is active again.
func (r *run) mockLocation(t *testing.T) {
	ctx := context.Background()
	driverIs := func(want string) {
		t.Helper()
		if err := eventually(ctx, 20*time.Second, func() error {
			var me driverapi.Driver
			r.driver.do(t, http.MethodGet, "/me", nil).expect(t, http.StatusOK, &me)
			if me.Status != want {
				return fmt.Errorf("driver is %s, want %s", me.Status, want)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	r.driverApp.mock.Store(true)
	driverIs("SUSPENDED")
	r.driverApp.mock.Store(false)
	r.driver.do(t, http.MethodPost, "/online", driverapi.OnlineRequest{VehicleId: r.vehicleID}).
		refused(t, http.StatusConflict, "https://errors.driver-supply.rh/NOT_ACTIVE")

	agent, lead := r.staff(t, "safety"), r.staff(t, "safetylead")
	var d opsapi.Driver
	agent.do(t, http.MethodGet, "/drivers/"+r.driverID, nil).expect(t, http.StatusOK, &d)
	caseID := ""
	if d.Actions != nil {
		for _, a := range *d.Actions {
			if a.ReasonCode != nil && *a.ReasonCode == "MOCK_LOCATION" && a.CaseId != nil {
				caseID = a.CaseId.String()
			}
		}
	}
	if caseID == "" {
		t.Fatalf("no suspension for mock location: %+v", d.Actions)
	}
	var c opsapi.SafetyCaseDetail
	agent.do(t, http.MethodGet, "/safety/cases/"+caseID, nil).expect(t, http.StatusOK, &c)
	if c.Case.Kind != "FRAUD" || c.Case.Priority != 3 || len(c.Flags) != 1 {
		t.Fatalf("case: %+v %+v", c.Case, c.Flags)
	}
	lead.do(t, http.MethodPost, "/safety/flags/"+c.Flags[0].FlagId+"/clear", opsapi.SafetyClear{Reason: "FALSE_POSITIVE"}).
		expect(t, http.StatusOK, nil)
	driverIs("ACTIVE")
}

// cardTesting is SAF-BR-06 across rider-bff, payments, trust-safety and the PSP's page: the
// rider has started two card setups; the third makes the page ask for 3-D Secure and the card
// is saved only after the code; from the sixth, adding a card is refused.
func (r *run) cardTesting(t *testing.T) {
	var cs riderapi.CardSetup
	r.rider.do(t, http.MethodPost, "/payment-methods/setup", nil).expect(t, http.StatusCreated, &cs)
	post := func(u string, v url.Values) (int, string) {
		t.Helper()
		res, err := plain.PostForm(u, v)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}
	code, page := post(cs.RedirectUrl, url.Values{"number": {"5555555555554444"}, "expiry": {"12/30"}, "cvc": {"123"}})
	if code != http.StatusOK || !strings.Contains(page, "3-D Secure") {
		t.Fatalf("third setup did not ask for 3-D Secure: %d", code)
	}
	confirm := riderapi.ConfirmCardRequest{SessionId: uuid.MustParse(cs.SessionId)}
	r.rider.do(t, http.MethodPost, "/payment-methods/confirm", confirm).
		refused(t, http.StatusConflict, "https://errors.payments.rh/SETUP_NOT_COMPLETED")
	if code, _ := post(cs.RedirectUrl+"/3ds", url.Values{"code": {"123456"}}); code != http.StatusOK {
		t.Fatalf("3-D Secure: %d", code)
	}
	var m riderapi.PaymentMethod
	r.rider.do(t, http.MethodPost, "/payment-methods/confirm", confirm).expect(t, http.StatusCreated, &m)

	for range 2 { // the fourth and fifth
		r.rider.do(t, http.MethodPost, "/payment-methods/setup", nil).expect(t, http.StatusCreated, nil)
	}
	r.rider.do(t, http.MethodPost, "/payment-methods/setup", nil).
		refused(t, http.StatusConflict, "https://errors.payments.rh/CARD_ADD_LIMITED")
}

// staff reuses a login's session across steps, as ops-bff limits sign-ins per address.
func (r *run) staff(t *testing.T, login string) *staff {
	t.Helper()
	if s := r.staffSessions[login]; s != nil {
		return s
	}
	if r.staffSessions == nil {
		r.staffSessions = map[string]*staff{}
	}
	s := signInStaff(t, login)
	r.staffSessions[login] = s
	return s
}

// searchFiltered checks dispatch's decision log for the job (as ops-bff, for a safety agent):
// the driver was a candidate and filtered with the reason.
func (r *run) searchFiltered(t *testing.T, jobID, reason string) error {
	t.Helper()
	m, err := grpcx.NewMesh(filepath.Join(st.root, st.env["MESH_CERT_DIR"]), rpcpolicy.OpsBFF, false)
	if err != nil {
		t.Fatal(err)
	}
	grpcx.UseMesh(m)
	defer grpcx.UseMesh(nil)
	cc, err := grpcx.Dial("localhost"+st.env["DISPATCH_GRPC_ADDR"], grpcx.ClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer cc.Close()
	ctx := metadata.AppendToOutgoingContext(context.Background(), "x-staff-id", "e2e-safety", "x-staff-roles", "safety_agent")
	res, err := dispatchv1.NewDispatchServiceClient(cc).ExplainJob(ctx, &dispatchv1.ExplainJobRequest{JobId: jobID})
	if err != nil {
		return err
	}
	for _, d := range res.GetDecisions() {
		for _, c := range d.GetCandidates() {
			if c.GetDriverId() == r.driverID {
				if c.GetFiltered() != reason {
					t.Fatalf("driver ranked %q, want %s", c.GetFiltered(), reason)
				}
				return nil
			}
		}
	}
	return fmt.Errorf("the driver was not a candidate in %d searches", len(res.GetDecisions()))
}

// setLongStop activates SAF-P-03 (an admin proposes and approves; not a four-eyes set).
func setLongStop(t *testing.T, d string) {
	t.Helper()
	admin := signInStaff(t, "admin")
	var p, a opsapi.ParamResult
	admin.do(t, http.MethodPost, "/params/trust-safety/trust-safety/proposals", opsapi.ParamProposal{
		Patch: map[string]any{"LongStop": d}, Note: "e2e: ride check long stop " + d}).expect(t, http.StatusOK, &p)
	admin.do(t, http.MethodPost, fmt.Sprintf("/params/trust-safety/trust-safety/versions/%d/approve", p.Set.Version),
		opsapi.ParamDecision{Note: "e2e"}).expect(t, http.StatusOK, &a)
	if a.Set.State != opsapi.ACTIVE {
		t.Fatalf("SAF-P-03 %s: %+v", d, a.Set)
	}
}

// rideCheck is SAF-FR-05 across the services: with SAF-P-03 at its 1-minute floor, the driver
// standing still on a started ride makes trust-safety ask both apps "Are you OK?"; the driver
// answers OK, the rider NEED_HELP, which opens a P1 RIDE_CHECK case for the safety team at once.
func (r *run) rideCheck(t *testing.T) {
	setLongStop(t, "1m")
	defer setLongStop(t, "4m")
	check := &safetyv1.RideCheckPrompted{}
	prompted := func(e *devicev1.DeviceEnvelope) bool {
		p := &safetyv1.RideCheckPrompted{}
		if proto.Unmarshal(e.GetPayload(), p) != nil || p.GetTripId() != r.tripID || p.GetKind() != "LONG_STOP" {
			return false
		}
		check = p
		return true
	}
	r.driverApp.await(t, "RideCheckPrompted", prompted, 100*time.Second)
	r.riderApp.await(t, "RideCheckPrompted", prompted, 15*time.Second)

	var ok driverapi.RideCheckAnswered
	r.driver.do(t, http.MethodPost, "/ride-checks/"+check.GetCheckId()+"/answer", driverapi.RideCheckAnswer{Answer: driverapi.OK}).
		expect(t, http.StatusOK, &ok)
	if ok.CaseId != nil {
		t.Fatalf("OK opened case %s", *ok.CaseId)
	}
	var help riderapi.RideCheckAnswered
	r.rider.do(t, http.MethodPost, "/ride-checks/"+check.GetCheckId()+"/answer", riderapi.RideCheckAnswer{Answer: riderapi.NEEDHELP}).
		expect(t, http.StatusOK, &help)
	if help.CaseId == nil {
		t.Fatal("NEED_HELP opened no case")
	}
	r.rider.do(t, http.MethodPost, "/ride-checks/"+uuid.NewString()+"/answer", riderapi.RideCheckAnswer{Answer: riderapi.OK}).
		refused(t, http.StatusNotFound, "https://errors.trust-safety.rh/RIDE_CHECK_NOT_FOUND")

	agent, lead := r.staff(t, "safety"), r.staff(t, "safetylead")
	var d opsapi.SafetyCaseDetail
	agent.do(t, http.MethodGet, "/safety/cases/"+*help.CaseId, nil).expect(t, http.StatusOK, &d)
	if d.Case.Kind != "RIDE_CHECK" || d.Case.Priority != 1 || len(d.Flags) != 0 {
		t.Fatalf("case %+v, flags %+v", d.Case, d.Flags)
	}
	var c opsapi.SafetyCase
	agent.do(t, http.MethodPost, "/safety/cases/"+*help.CaseId+"/ack", nil).expect(t, http.StatusOK, &c)
	lead.do(t, http.MethodPost, "/safety/cases/"+*help.CaseId+"/resolve", opsapi.SafetyResolve{ResolutionCode: "NO_ISSUE"}).
		expect(t, http.StatusOK, &c)
}

func (r *run) sosCase(t *testing.T) {
	ctx := context.Background()
	if err := eventually(ctx, 15*time.Second, func() error {
		if v, st := sharedTrip(t, r.shareToken); st != http.StatusOK || v.ExpiresAtMs == nil {
			return fmt.Errorf("share page %d %+v: no expiry after the trip ended", st, v)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	var sos riderapi.SosRaised
	r.rider.do(t, http.MethodPost, "/trips/"+r.tripID+"/sos", riderapi.SosRequest{
		Point: riderapi.LatLng{Lat: r.dropoff[0], Lng: r.dropoff[1]}}).expect(t, http.StatusOK, &sos)
	if _, st := sharedTrip(t, r.shareToken); st != http.StatusOK || sos.ShareLink != nil {
		t.Fatalf("the SOS replaced the link the rider had sent: %d", st) // SAF-BR-17
	}
	driverStatus := func(want string) {
		t.Helper()
		if err := eventually(ctx, 15*time.Second, func() error {
			var me driverapi.Driver
			r.driver.do(t, http.MethodGet, "/me", nil).expect(t, http.StatusOK, &me)
			if me.Status != want {
				return fmt.Errorf("driver is %s, want %s", me.Status, want)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	driverStatus("SUSPENDED")
	r.sosCaseID = sos.CaseId

	agent := r.staff(t, "safety")
	var q opsapi.SafetyCaseList
	agent.do(t, http.MethodGet, "/safety/cases", nil).expect(t, http.StatusOK, &q)
	// Only an older case of the same priority, left open on this stack, may come before it.
	at := slices.IndexFunc(q.Cases, func(x opsapi.SafetyCase) bool { return x.CaseId == sos.CaseId })
	if at < 0 || q.Cases[at].Priority != 1 || slices.ContainsFunc(q.Cases[:max(at, 0)], func(x opsapi.SafetyCase) bool {
		return x.Priority != 1 || x.OpenedAtMs > q.Cases[at].OpenedAtMs
	}) {
		t.Fatalf("queue %+v, want case %s before anything newer or less urgent", q.Cases, sos.CaseId)
	}
	var c opsapi.SafetyCase
	agent.do(t, http.MethodPost, "/safety/cases/"+sos.CaseId+"/ack", nil).expect(t, http.StatusOK, &c)
	if c.AckedAtMs == nil {
		t.Fatalf("ack: %+v", c)
	}
	agent.do(t, http.MethodPost, "/safety/cases/"+sos.CaseId+"/resolve", opsapi.SafetyResolve{ResolutionCode: "NO_ISSUE"}).
		refused(t, http.StatusForbidden, "https://errors.trust-safety.rh/SAFETY_LEAD_REQUIRED")

	var d opsapi.SafetyCaseDetail
	agent.do(t, http.MethodGet, "/safety/cases/"+sos.CaseId, nil).expect(t, http.StatusOK, &d)
	if len(d.Flags) != 1 || d.Flags[0].SubjectId != r.driverID || d.Flags[0].Action != "SUSPEND_DRIVER" {
		t.Fatalf("flags %+v", d.Flags)
	}
	agent.do(t, http.MethodPost, "/safety/flags/"+d.Flags[0].FlagId+"/clear", opsapi.SafetyClear{Reason: "CALLED_BOTH"}).
		refused(t, http.StatusForbidden, "https://errors.ops-bff.rh/ROLE_REQUIRED")

	lead := r.staff(t, "safetylead")
	lead.do(t, http.MethodPost, "/safety/flags/"+d.Flags[0].FlagId+"/clear", opsapi.SafetyClear{Reason: "CALLED_BOTH"}).
		expect(t, http.StatusOK, &c)
	driverStatus("ACTIVE")
	lead.do(t, http.MethodPost, "/safety/cases/"+sos.CaseId+"/resolve", opsapi.SafetyResolve{ResolutionCode: "NO_ISSUE"}).
		expect(t, http.StatusOK, &c)
	if c.State != "RESOLVED" {
		t.Fatalf("resolve: %+v", c)
	}
}

// caseEvidence is SAF-BR-13: the SOS case holds a copy of the trip and its trace, every read is
// in the timeline, and only the safety lead places and lifts a legal hold.
func (r *run) caseEvidence(t *testing.T) {
	ctx := context.Background()
	agent, lead := r.staff(t, "safety"), r.staff(t, "safetylead")
	var ev opsapi.SafetyEvidence
	if err := eventually(ctx, 15*time.Second, func() error {
		agent.do(t, http.MethodGet, "/safety/cases/"+r.sosCaseID+"/evidence", nil).expect(t, http.StatusOK, &ev)
		if len(ev.Items) < 2 {
			return fmt.Errorf("%d evidence items", len(ev.Items))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	sources := map[string]opsapi.SafetyEvidenceItem{}
	for _, it := range ev.Items {
		sources[it.Source] = it
	}
	if trip := sources["TRIP"]; trip.Content["trip_id"] != r.tripID || len(trip.Sha256) != 64 {
		t.Fatalf("trip evidence %+v", trip)
	}
	if _, ok := sources["TRACE"].Content["points"]; !ok {
		t.Fatalf("trace evidence without points: %+v", sources["TRACE"])
	}
	var d opsapi.SafetyCaseDetail
	agent.do(t, http.MethodGet, "/safety/cases/"+r.sosCaseID, nil).expect(t, http.StatusOK, &d)
	reads := 0
	for _, e := range d.Timeline {
		if e.Type == "EVIDENCE_READ" {
			reads++
		}
	}
	if reads == 0 || d.Case.PurgeAfterMs == nil {
		t.Fatalf("timeline reads %d, purge_after %v", reads, d.Case.PurgeAfterMs)
	}

	ref := "IPD-E2E-1"
	agent.do(t, http.MethodPost, "/safety/cases/"+r.sosCaseID+"/holds", opsapi.LegalHoldRequest{Reason: "police request"}).
		refused(t, http.StatusForbidden, "https://errors.ops-bff.rh/ROLE_REQUIRED")
	var h opsapi.LegalHold
	lead.do(t, http.MethodPost, "/safety/cases/"+r.sosCaseID+"/holds", opsapi.LegalHoldRequest{Reason: "police request",
		AuthorityRef: &ref}).expect(t, http.StatusOK, &h)
	var c opsapi.SafetyCaseDetail
	lead.do(t, http.MethodGet, "/safety/cases/"+r.sosCaseID, nil).expect(t, http.StatusOK, &c)
	if c.Case.LegalHold == nil || !*c.Case.LegalHold {
		t.Fatalf("case not on hold: %+v", c.Case)
	}
	var list opsapi.LegalHoldList
	lead.do(t, http.MethodGet, "/safety/holds?case_id="+r.sosCaseID, nil).expect(t, http.StatusOK, &list)
	if len(list.Holds) != 1 || list.Holds[0].HoldId != h.HoldId {
		t.Fatalf("holds %+v", list.Holds)
	}
	lead.do(t, http.MethodPost, "/safety/holds/"+h.HoldId+"/lift", opsapi.LegalHoldNote{Reason: "police closed the file"}).
		expect(t, http.StatusOK, &h)
	if h.LiftedAtMs == nil {
		t.Fatalf("lift: %+v", h)
	}
}

func ptr[T any](v T) *T { return &v }
