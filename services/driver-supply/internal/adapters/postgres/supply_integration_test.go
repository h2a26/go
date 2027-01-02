package postgres_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"

	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/authn"
	"github.com/h2a26/go/internal/clock"
	"github.com/h2a26/go/internal/driverstate"
	"github.com/h2a26/go/internal/fieldcrypt"
	"github.com/h2a26/go/internal/kafkax"
	"github.com/h2a26/go/internal/pgdb/pgtest"
	"github.com/h2a26/go/internal/svctypes"
	"github.com/h2a26/go/internal/valkeyx/valkeytest"
	"github.com/h2a26/go/services/driver-supply/internal/adapters/devvendor"
	"github.com/h2a26/go/services/driver-supply/internal/adapters/events"
	"github.com/h2a26/go/services/driver-supply/internal/adapters/postgres"
	"github.com/h2a26/go/services/driver-supply/internal/app"
	"github.com/h2a26/go/services/driver-supply/internal/domain"
	"github.com/h2a26/go/services/driver-supply/migrations"
)

type fakeIdentity struct {
	mu        sync.Mutex
	confirmed map[string]string
}

func (f *fakeIdentity) ConfirmDevice(_ context.Context, driverID, deviceID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.confirmed[driverID] = deviceID
	return nil
}

type fakeRisk struct{ err error }

func (f *fakeRisk) CheckGoOnline(context.Context, string, string) (bool, error) {
	return f.err == nil, f.err
}

type env struct {
	svc      *app.Service
	pool     *pgxpool.Pool
	state    driverstate.Store
	clock    *clock.Fake
	vendor   *devvendor.Liveness
	risk     *fakeRisk
	identity *fakeIdentity
	photos   *fakePhotos
}

func setup(t *testing.T) env {
	t.Helper()
	pool := pgtest.Pool(t, migrations.FS)
	st := driverstate.Store{Client: valkeytest.Client(t)}
	crypto, err := fieldcrypt.NewLocal("driver-supply", []byte("integration-test-secret-0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	e := env{pool: pool, state: st, clock: clock.NewFake(time.Now()), vendor: devvendor.NewLiveness(devvendor.Pass),
		risk: &fakeRisk{}, identity: &fakeIdentity{confirmed: map[string]string{}},
		photos: &fakePhotos{objects: map[string][]byte{}}}
	e.svc = app.New(app.Deps{Store: postgres.Store{Pool: pool}, State: st, Risk: e.risk, Vendor: e.vendor, Identity: e.identity,
		Crypto: crypto, Clock: e.clock, Params: domain.DefaultParams(), LivenessSecret: []byte("draw"), Objects: e.photos})
	e.svc.Params.Ref = "driver-supply@/v3"
	return e
}

func must[T any](t *testing.T) func(T, error) T {
	return func(v T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func reason(err error) string {
	var ae *apperr.Error
	if errors.As(err, &ae) {
		return ae.Reason
	}
	return fmt.Sprintf("not an apperr: %v", err)
}

func (e env) count(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// onboard takes a new driver to ACTIVE and returns the driver and vehicle ids.
func (e env) onboard(t *testing.T, expires domain.Date) (string, string) {
	t.Helper()
	return e.onboardWith(t, expires, app.NewVehicle{Make: "Perodua", Model: "Myvi", Colour: "Silver", Year: 2023, Seats: 4})
}

// onboardWith is onboard with the given vehicle (DriverID and Plate are filled in).
func (e env) onboardWith(t *testing.T, expires domain.Date, nv app.NewVehicle) (string, string) {
	t.Helper()
	ctx := context.Background()
	id := uuid.NewString()
	if err := e.svc.EnsureDriver(ctx, id); err != nil {
		t.Fatal(err)
	}
	must[app.DriverView](t)(e.svc.UpsertProfile(ctx, app.Profile{DriverID: id, DisplayName: "Aminah", City: "kul",
		LegalName: "Aminah binti Ali", ICNumber: fmt.Sprintf("%012d", rand.Int64N(1e12))}))
	nv.DriverID, nv.Plate = id, fmt.Sprintf("T %d", rand.IntN(1e8))
	v := must[domain.Vehicle](t)(e.svc.AddVehicle(ctx, nv))
	var docs []domain.Document
	for _, k := range domain.Required(v.ID) {
		n := app.NewDocument{DriverID: id, Kind: k, Number: "X123"}
		if k.ForVehicle() {
			n.VehicleID = v.ID
		}
		if k.Tracked() {
			n.ExpiresOn = expires.String()
		}
		docs = append(docs, must[domain.Document](t)(e.paper(t, n)))
	}
	if v := must[app.DriverView](t)(e.svc.SubmitForReview(ctx, id)); v.Driver.Status != domain.InReview {
		t.Fatalf("after submit: %s", v.Driver.Status)
	}
	for _, d := range docs {
		if _, _, err := e.svc.ReviewDocument(ctx, app.Review{DocumentID: d.ID, Approve: true, Reviewer: "ops-1"}); err != nil {
			t.Fatal(err)
		}
	}
	e.lesson(t, id)
	if v := must[app.DriverView](t)(e.svc.AcceptTerms(ctx, id, domain.DefaultParams().TermsVersion)); v.Driver.Status != domain.Active {
		t.Fatalf("after terms: %s", v.Driver.Status)
	}
	return id, v.ID
}

func (e env) passLiveness(t *testing.T, driverID, purpose, device string) {
	t.Helper()
	ctx := context.Background()
	sid, _, err := e.svc.StartLiveness(ctx, driverID, purpose, device)
	if err != nil {
		t.Fatal(err)
	}
	if r, err := e.svc.CompleteLiveness(ctx, sid); err != nil || r != app.LivenessPassed {
		t.Fatalf("liveness: %s %v", r, err)
	}
}

func (e env) goOnline(driverID, vehicleID string) (app.Online, error) {
	return e.svc.GoOnline(context.Background(), app.GoOnline{DriverID: driverID, VehicleID: vehicleID, DeviceID: "dev-1",
		Attestation: "PASSED", AttestedAt: e.clock.Now().Add(-time.Hour), DeviceConfirmed: true})
}

func (e env) readyDriver(t *testing.T) (string, string) {
	id, v := e.onboard(t, domain.Today(e.clock.Now()).AddDays(365))
	e.passLiveness(t, id, domain.LivenessPeriodic, "")
	return id, v
}

func TestOnboardingToActive(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	id, vid := e.onboard(t, domain.Today(e.clock.Now()).AddDays(365))
	vs := must[[]domain.Vehicle](t)(e.svc.ListVehicles(ctx, id))
	if len(vs) != 1 || vs[0].ID != vid || vs[0].State != domain.VehicleActive || len(vs[0].Tiers) != 1 {
		t.Fatalf("vehicle: %+v", vs)
	}
	if n := e.count(t, `SELECT count(*) FROM outbox WHERE ce_type = 'rh.driversupply.v1.DriverApproved'`); n != 1 {
		t.Fatalf("DriverApproved events = %d", n)
	}
	if n := e.count(t, `SELECT count(*) FROM drivers WHERE id = $1 AND ic_bidx IS NOT NULL AND legal_name_enc IS NOT NULL`, id); n != 1 {
		t.Fatal("identity fields not stored encrypted")
	}

	// One person, one account.
	other := uuid.NewString()
	_ = e.svc.EnsureDriver(ctx, other)
	_ = e.svc.EnsureDriver(ctx, other) // a redelivered AccountCreated is a no-op
	_, err := e.svc.UpsertProfile(ctx, app.Profile{DriverID: other, DisplayName: "B", City: "KUL", LegalName: "B",
		ICNumber: "000000000000"})
	if err != nil {
		t.Fatal(err)
	}

	// A rejection during review sends the driver back to upload.
	id2 := uuid.NewString()
	_ = e.svc.EnsureDriver(ctx, id2)
	must[app.DriverView](t)(e.svc.UpsertProfile(ctx, app.Profile{DriverID: id2, DisplayName: "C", City: "KUL", LegalName: "C",
		ICNumber: fmt.Sprintf("%012d", rand.Int64N(1e12))}))
	if _, err := e.svc.SubmitForReview(ctx, id2); reason(err) != domain.ReasonDocumentsIncomplete {
		t.Fatalf("submit without documents: %v", err)
	}
	if _, err := e.svc.UpsertProfile(ctx, app.Profile{DriverID: id2, LegalName: "D", ICNumber: "000000000000"}); reason(err) != domain.ReasonICTaken {
		t.Fatalf("second account for one IC: %v", err)
	}
}

func TestGoOnlineOffline(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	id, vid := e.onboard(t, domain.Today(e.clock.Now()).AddDays(365))

	if o := must[app.Online](t)(e.goOnline(id, vid)); o.LivenessPurpose != domain.LivenessPeriodic {
		t.Fatalf("first go-online without a selfie: %+v", o)
	}
	e.passLiveness(t, id, domain.LivenessPeriodic, "")
	o := must[app.Online](t)(e.goOnline(id, vid))
	if o.SessionID == "" {
		t.Fatalf("not online: %+v", o)
	}
	if again := must[app.Online](t)(e.goOnline(id, vid)); again.SessionID != o.SessionID {
		t.Fatal("retry opened a second session")
	}
	if e.count(t, "SELECT count(*) FROM online_sessions WHERE id = $1 AND params_version = 'driver-supply@/v3'", o.SessionID) != 1 {
		t.Fatal("the session did not record its parameter version")
	}
	snap := must[driverstate.Snapshot](t)(e.state.Get(ctx, id))
	if snap.State != driverstate.Available || !svctypes.Default().Has(snap.TierMask, "car") || svctypes.Default().Has(snap.TierMask, "car_plus") || !snap.CashOK {
		t.Fatalf("driver state: %+v", snap)
	}
	if st := must[app.OnlineStatus](t)(e.svc.GetOnlineStatus(ctx, id)); !st.Online || st.Session.VehicleID != vid {
		t.Fatalf("online status: %+v", st)
	}
	card := must[app.Card](t)(e.svc.GetDriverCard(ctx, id))
	if card.DisplayName != "Aminah" || card.Vehicle.Model != "Myvi" {
		t.Fatalf("card: %+v", card)
	}
	// Cash preference reaches dispatch at once.
	if err := e.svc.SetPreferences(ctx, id, false); err != nil {
		t.Fatal(err)
	}
	if snap := must[driverstate.Snapshot](t)(e.state.Get(ctx, id)); snap.CashOK {
		t.Fatal("cash_ok still set")
	}
	// Asking to go online again keeps what holds now, not what held when the session started.
	must[app.Online](t)(e.goOnline(id, vid))
	if snap := must[driverstate.Snapshot](t)(e.state.Get(ctx, id)); snap.CashOK {
		t.Fatal("going online again brought cash jobs back")
	}

	e.clock.Advance(90 * time.Minute)
	if st := must[string](t)(e.svc.GoOffline(ctx, id, domain.OfflineDriver)); st != app.StatusOffline {
		t.Fatalf("go offline: %s", st)
	}
	if snap := must[driverstate.Snapshot](t)(e.state.Get(ctx, id)); snap.State != driverstate.Offline {
		t.Fatalf("state after offline: %s", snap.State)
	}
	if n := e.count(t, `SELECT coalesce(sum(seconds), 0) FROM online_hours_daily WHERE driver_id = $1`, id); n < 5390 || n > 5410 {
		t.Fatalf("online seconds = %d, want 5400", n)
	}
	if got := e.shiftEnds(t, id); len(got) != 0 {
		t.Fatalf("a driver who went offline was told %v", got)
	}
	for _, typ := range []string{"DriverWentOnline", "DriverWentOffline", "DriverAttributesChanged"} {
		if n := e.count(t, `SELECT count(*) FROM outbox WHERE ce_type = $1`, "rh.driversupply.v1."+typ); n != 1 {
			t.Fatalf("%s events = %d", typ, n)
		}
	}
}

func TestGoOnlineRefusals(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	id, vid := e.readyDriver(t)
	try := func(mut func(*app.GoOnline)) (app.Online, error) {
		r := app.GoOnline{DriverID: id, VehicleID: vid, DeviceID: "dev-1", Attestation: "PASSED",
			AttestedAt: e.clock.Now().Add(-time.Hour), DeviceConfirmed: true}
		mut(&r)
		return e.svc.GoOnline(ctx, r)
	}
	if _, err := try(func(r *app.GoOnline) { r.Attestation = "FAILED" }); reason(err) != domain.ReasonAttestationFailed {
		t.Fatalf("failed attestation: %v", err)
	}
	if _, err := try(func(r *app.GoOnline) { r.AttestedAt = e.clock.Now().Add(-30 * time.Hour) }); reason(err) != domain.ReasonAttestationStale {
		t.Fatalf("stale attestation: %v", err)
	}
	if _, err := try(func(r *app.GoOnline) { r.VehicleID = uuid.NewString() }); reason(err) != domain.ReasonVehicleNotEligible {
		t.Fatalf("someone else's vehicle: %v", err)
	}
	// A new device needs a selfie; passing it confirms the device with identity.
	if o, err := try(func(r *app.GoOnline) { r.DeviceConfirmed = false; r.DeviceID = "dev-2" }); err != nil || o.LivenessPurpose != domain.LivenessNewDevice {
		t.Fatalf("new device: %+v %v", o, err)
	}
	e.passLiveness(t, id, domain.LivenessNewDevice, "dev-2")
	if e.identity.confirmed[id] != "dev-2" {
		t.Fatal("identity.ConfirmDevice not called")
	}

	_, _ = e.pool.Exec(ctx, `INSERT INTO driver_debt VALUES ($1, false, true, now())`, id)
	if _, err := try(func(*app.GoOnline) {}); reason(err) != domain.ReasonDebtOverLimit {
		t.Fatalf("debt: %v", err)
	}
	_, _ = e.pool.Exec(ctx, `DELETE FROM driver_debt`)

	// CheckRisk down: open for a clean driver, closed with an uncleared local flag.
	e.risk.err = errors.New("trust-safety down")
	_, _ = e.pool.Exec(ctx, `INSERT INTO risk_flags_local VALUES ($1, 'DEVICE', 'dev-1', 'EMULATOR', 'BLOCK', false, now())`, uuid.NewString())
	if _, err := try(func(*app.GoOnline) {}); reason(err) != domain.ReasonRiskDenied {
		t.Fatalf("risk down with a flag: %v", err)
	}
	_, _ = e.pool.Exec(ctx, `UPDATE risk_flags_local SET cleared = true`)
	if o, err := try(func(*app.GoOnline) {}); err != nil || o.SessionID == "" {
		t.Fatalf("risk down, clean driver: %+v %v", o, err)
	}
}

// Going offline during a trip waits for the trip; the trip's end then closes the session.
func TestPendingOfflineDuringTrip(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	id, vid := e.readyDriver(t)
	must[app.Online](t)(e.goOnline(id, vid))
	step := func(from, to driverstate.State, honour bool) {
		t.Helper()
		if r, err := e.state.CAS(ctx, id, driverstate.CAS{From: []driverstate.State{from}, To: to, HonourPendingOffline: honour}); err != nil || !r.OK {
			t.Fatalf("%s → %s: %+v %v", from, to, r, err)
		}
	}
	step(driverstate.Available, driverstate.Offered, false)     // dispatch
	step(driverstate.Offered, driverstate.EnRoutePickup, false) // location on DriverAssigned
	if st := must[string](t)(e.svc.GoOffline(ctx, id, domain.OfflineDriver)); st != app.StatusPending {
		t.Fatalf("offline on a trip: %s", st)
	}
	if st := must[app.OnlineStatus](t)(e.svc.GetOnlineStatus(ctx, id)); !st.Online || !st.Session.PendingOffline {
		t.Fatalf("status while pending: %+v", st)
	}
	step(driverstate.EnRoutePickup, driverstate.Available, true) // location on DriverUnassigned
	b, _ := proto.Marshal(&tripv1.DriverUnassigned{TripId: uuid.NewString(), DriverId: id, SearchRound: 1})
	if err := events.Trips(e.svc)(ctx, &kgo.Record{Value: b, Headers: []kgo.RecordHeader{
		{Key: kafkax.HeaderType, Value: []byte("rh.trip.v1.DriverUnassigned")}}}); err != nil {
		t.Fatal(err)
	}
	if st := must[app.OnlineStatus](t)(e.svc.GetOnlineStatus(ctx, id)); st.Online {
		t.Fatal("session still open after the driver left the trip")
	}
	if n := e.count(t, `SELECT count(*) FROM online_sessions WHERE driver_id = $1 AND end_reason = 'PENDING_OFFLINE'`, id); n != 1 {
		t.Fatal("session not closed as PENDING_OFFLINE")
	}
}

// slowState delays the move to available, widening the window between GoOnline's commit
// and its Valkey write in which a suspension's forced offline can land.
type slowState struct{ app.DriverState }

func (s slowState) CAS(ctx context.Context, id string, c driverstate.CAS) (driverstate.Result, error) {
	if c.To == driverstate.Available {
		time.Sleep(time.Duration(rand.IntN(15)) * time.Millisecond)
	}
	return s.DriverState.CAS(ctx, id, c)
}

// GoOnline racing a suspension never leaves a suspended driver available (TSD §11).
func TestGoOnlineRacingSuspension(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	d := e.svc.Deps
	d.State = slowState{e.state}
	e.svc = app.New(d)
	for i := range 25 {
		id, vid := e.readyDriver(t)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); _, _ = e.goOnline(id, vid) }()
		go func() {
			defer wg.Done()
			time.Sleep(time.Duration(rand.IntN(10)) * time.Millisecond) // sometimes after GoOnline's commit
			_, _, _ = e.svc.Suspend(ctx, app.ActionRequest{DriverID: id, Reason: "SUSPECTED_FRAUD", Evidence: "PAYMENT_RECORDS", Actor: "ops-1"})
		}()
		wg.Wait()
		snap := must[driverstate.Snapshot](t)(e.state.Get(ctx, id))
		st := must[app.OnlineStatus](t)(e.svc.GetOnlineStatus(ctx, id))
		if snap.State == driverstate.Available || st.Online {
			t.Fatalf("round %d: suspended driver left %s, session open=%v", i, snap.State, st.Online)
		}
	}
}

func TestSuspendAndReactivate(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	id, vid := e.readyDriver(t)
	must[app.Online](t)(e.goOnline(id, vid))
	s1, _, err := e.svc.Suspend(ctx, app.ActionRequest{DriverID: id, Reason: "SAFETY_REPORT", Evidence: "RIDER_REPORT", Actor: "ops-1"})
	if err != nil {
		t.Fatal(err)
	}
	if e.count(t, "SELECT count(*) FROM driver_actions WHERE id = $1 AND params_version = 'driver-supply@/v3'", s1.ID) != 1 {
		t.Fatal("the suspension did not record the appeal window's parameter version")
	}
	if snap := must[driverstate.Snapshot](t)(e.state.Get(ctx, id)); snap.State != driverstate.Offline {
		t.Fatalf("suspended driver state %s", snap.State)
	}
	// DRV-BR-19: the phone hears that the account is stopped, not that a rider reported it.
	if got := e.shiftEnds(t, id); !slices.Equal(got, []string{"ACCOUNT_STOPPED"}) {
		t.Fatalf("shift ended: %v", got)
	}
	s2, _, _ := e.svc.Suspend(ctx, app.ActionRequest{DriverID: id, Reason: "SUSPECTED_FRAUD", Evidence: "PAYMENT_RECORDS", Actor: "ops-2"})
	if _, err := e.goOnline(id, vid); reason(err) != domain.ReasonNotActive {
		t.Fatalf("online while suspended: %v", err)
	}
	if _, st, _ := e.svc.Reactivate(ctx, id, s1.ID, "ops-1"); st != domain.Suspended {
		t.Fatalf("one reason left: %s", st)
	}
	if _, _, err := e.svc.Reactivate(ctx, id, s1.ID, "ops-1"); reason(err) != domain.ReasonActionNotFound {
		t.Fatalf("resolving twice: %v", err)
	}
	if _, st, _ := e.svc.Reactivate(ctx, id, s2.ID, "ops-2"); st != domain.Active {
		t.Fatalf("all resolved: %s", st)
	}
	if o, err := e.goOnline(id, vid); err != nil || o.SessionID == "" {
		t.Fatalf("online after reactivation: %+v %v", o, err)
	}
	if _, err := e.svc.Deactivate(ctx, app.ActionRequest{DriverID: id, Reason: "SUSPECTED_FRAUD", Evidence: "PAYMENT_RECORDS", Actor: "ops-3"}); err != nil {
		t.Fatal(err)
	}
	if st := must[app.OnlineStatus](t)(e.svc.GetOnlineStatus(ctx, id)); st.Online {
		t.Fatal("deactivated driver still online")
	}
}

func TestSelfieMismatchSuspends(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	id, vid := e.readyDriver(t)
	must[app.Online](t)(e.goOnline(id, vid))
	e.vendor.Set(devvendor.Mismatch)
	sid := must[string](t)(func() (string, error) {
		s, _, err := e.svc.StartLiveness(ctx, id, domain.LivenessRandom, "")
		return s, err
	}())
	other := authn.WithClaims(ctx, &authn.Claims{RegisteredClaims: jwt.RegisteredClaims{Subject: uuid.NewString()}, Role: "driver"})
	if _, err := e.svc.CompleteLiveness(other, sid); apperr.KindOf(err) != apperr.NotFound {
		t.Fatalf("another driver completed the check: %v", err)
	}
	if r := must[string](t)(e.svc.CompleteLiveness(ctx, sid)); r != app.LivenessFailed {
		t.Fatalf("result %s", r)
	}
	v := must[app.DriverView](t)(e.svc.GetDriver(ctx, id))
	if v.Driver.Status != domain.Suspended || len(v.Open) != 1 || v.Open[0].Reason != domain.SuspendSelfieMismatch || v.Open[0].AppealUntil.IsZero() {
		t.Fatalf("after mismatch: %+v", v)
	}
	if st := must[app.OnlineStatus](t)(e.svc.GetOnlineStatus(ctx, id)); st.Online {
		t.Fatal("still online after a mismatch")
	}
	// Vendor down: a due periodic check within 2 × DRV-P-01 is graced once.
	e.vendor.Set(devvendor.Down)
	if _, _, err := e.svc.StartLiveness(ctx, id, domain.LivenessPeriodic, ""); apperr.KindOf(err) != apperr.Unavailable {
		t.Fatalf("start with vendor down: %v", err)
	}
}

func TestDocumentExpiry(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	today := domain.Today(e.clock.Now())
	id, vid := e.onboard(t, today.AddDays(31))
	e.passLiveness(t, id, domain.LivenessPeriodic, "")
	must[app.Online](t)(e.goOnline(id, vid))

	e.clock.Advance(24 * time.Hour) // 30 days left
	r := must[app.ExpiryResult](t)(e.svc.ExpireDocuments(ctx))
	if r.Reminded != 4 || r.Expired != 0 { // LICENCE, PSV, EVP, INSURANCE
		t.Fatalf("30-day run: %+v", r)
	}
	if again := must[app.ExpiryResult](t)(e.svc.ExpireDocuments(ctx)); again.Reminded != 0 {
		t.Fatal("reminders sent twice")
	}
	e.clock.Advance(30 * 24 * time.Hour) // expiry date: invalid today
	if _, err := e.svc.GoOffline(ctx, id, domain.OfflineDriver); err != nil {
		t.Fatal(err)
	}
	e.passLiveness(t, id, domain.LivenessPeriodic, "")
	if _, err := e.goOnline(id, vid); reason(err) != domain.ReasonDocumentExpired {
		t.Fatalf("online on the expiry date: %v", err)
	}
	must[app.Online](t)(func() (app.Online, error) { // put them back online to see the job force them off
		_, _ = e.pool.Exec(ctx, `UPDATE documents SET expires_on = expires_on + 1`)
		defer func() { _, _ = e.pool.Exec(ctx, `UPDATE documents SET expires_on = expires_on - 1`) }()
		return e.goOnline(id, vid)
	}())
	r = must[app.ExpiryResult](t)(e.svc.ExpireDocuments(ctx))
	if r.Expired != 4 || r.Suspended != 1 {
		t.Fatalf("expiry run: %+v", r)
	}
	v := must[app.DriverView](t)(e.svc.GetDriver(ctx, id))
	if v.Driver.Status != domain.Suspended || v.Open[0].Reason != domain.SuspendDocumentExpired {
		t.Fatalf("after expiry: %+v", v.Driver)
	}
	if st := must[app.OnlineStatus](t)(e.svc.GetOnlineStatus(ctx, id)); st.Online {
		t.Fatal("still online with expired documents")
	}
	// Renewals approved by review reactivate automatically.
	for _, k := range []domain.DocKind{domain.Licence, domain.PSV, domain.EVP, domain.Insurance} {
		n := app.NewDocument{DriverID: id, Kind: k, ExpiresOn: domain.Today(e.clock.Now()).AddDays(365).String()}
		if k.ForVehicle() {
			n.VehicleID = vid
		}
		d := must[domain.Document](t)(e.paper(t, n))
		if _, _, err := e.svc.ReviewDocument(ctx, app.Review{DocumentID: d.ID, Approve: true, Reviewer: "ops-1"}); err != nil {
			t.Fatal(err)
		}
	}
	if v := must[app.DriverView](t)(e.svc.GetDriver(ctx, id)); v.Driver.Status != domain.Active || len(v.Open) != 0 {
		t.Fatalf("after renewal: %s open=%d", v.Driver.Status, len(v.Open))
	}
	if o, err := e.goOnline(id, vid); err != nil || o.SessionID == "" {
		t.Fatalf("online after renewal: %+v %v", o, err)
	}
}

// The papers of a car taken out of use run out too; that does not bring the car back.
func TestExpiryLeavesAnInactiveCarAlone(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	_, vid := e.onboard(t, domain.Today(e.clock.Now()).AddDays(31))
	if _, err := e.pool.Exec(ctx, `UPDATE vehicles SET state = 'INACTIVE' WHERE id = $1`, vid); err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(32 * 24 * time.Hour)
	must[app.ExpiryResult](t)(e.svc.ExpireDocuments(ctx))
	if n := e.count(t, `SELECT count(*) FROM vehicles WHERE id = $1 AND state = 'INACTIVE'`, vid); n != 1 {
		t.Fatal("an expired paper brought a car back from out of use")
	}
}

func TestSweeper(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	quiet, qv := e.readyDriver(t)
	gone, gv := e.readyDriver(t)
	lively, lv := e.readyDriver(t)
	for _, d := range [][2]string{{quiet, qv}, {gone, gv}, {lively, lv}} {
		must[app.Online](t)(e.goOnline(d[0], d[1]))
	}
	e.clock.Advance(6 * time.Minute)
	// lively pinged a minute ago (the location indexer writes ts); gone's hash expired.
	_ = e.state.Client.Do(ctx, e.state.Client.B().Hset().Key(driverstate.Key(lively)).FieldValue().
		FieldValue("ts", fmt.Sprint(e.clock.Now().Add(-time.Minute).UnixMilli())).Build()).Error()
	_ = e.state.Client.Do(ctx, e.state.Client.B().Del().Key(driverstate.Key(gone)).Build()).Error()

	r := must[app.SweepResult](t)(e.svc.Sweep(ctx))
	if r.Checked != 3 || r.NoSignal != 1 || r.Closed != 1 {
		t.Fatalf("sweep: %+v", r)
	}
	if n := e.count(t, `SELECT count(*) FROM online_sessions WHERE ended_at IS NULL`); n != 1 {
		t.Fatalf("open sessions = %d, want 1 (lively)", n)
	}
	if snap := must[driverstate.Snapshot](t)(e.state.Get(ctx, quiet)); snap.State != driverstate.Offline {
		t.Fatalf("quiet driver %s", snap.State)
	}
	if a, b := e.shiftEnds(t, quiet), e.shiftEnds(t, lively); !slices.Equal(a, []string{"NO_SIGNAL"}) || len(b) != 0 {
		t.Fatalf("shift ended: quiet %v, lively %v", a, b)
	}
}

// shiftEnds are the reasons the driver's phone was given for a shift the server ended.
func (e *env) shiftEnds(t *testing.T, driverID string) []string {
	t.Helper()
	rows, err := e.pool.Query(context.Background(),
		`SELECT payload FROM outbox WHERE topic = $1 AND msg_key = convert_to($2, 'UTF8') ORDER BY created_at, id`, app.TopicDevice, driverID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var b []byte
		var m devicev1.OutboundMessage
		var p devicev1.ShiftEnded
		if err := rows.Scan(&b); err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(proto.Unmarshal(b, &m), proto.Unmarshal(m.GetEnvelope().GetPayload(), &p)); err != nil {
			t.Fatal(err)
		}
		if m.GetUserId() != driverID || m.GetEnvelope().GetType() != "ShiftEnded" || !m.GetMustSee() {
			t.Fatalf("message: %v", &m)
		}
		out = append(out, p.GetReason())
	}
	return out
}

// PAY-BR-09 via payments' DriverDebtStatusChanged: cash stops at once for an online
// driver, a late older status changes nothing, and online_blocked refuses the next go-online.
func TestDebtStatusFromPayments(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	id, vid := e.readyDriver(t)
	must[app.Online](t)(e.goOnline(id, vid))
	at := e.clock.Now()
	if err := e.svc.DebtChanged(ctx, id, app.Debt{CashAllowed: false}, at); err != nil {
		t.Fatal(err)
	}
	if snap := must[driverstate.Snapshot](t)(e.state.Get(ctx, id)); snap.CashOK {
		t.Fatal("cash still offered over the debt limit")
	}
	if err := e.svc.DebtChanged(ctx, id, app.Debt{CashAllowed: true}, at.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if e.count(t, `SELECT count(*) FROM driver_debt WHERE driver_id = $1 AND NOT cash_allowed`, id) != 1 {
		t.Fatal("an older status overwrote a newer one")
	}
	if err := e.svc.DebtChanged(ctx, id, app.Debt{OnlineBlocked: true}, at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.GoOffline(ctx, id, domain.OfflineDriver); err != nil {
		t.Fatal(err)
	}
	if _, err := e.goOnline(id, vid); reason(err) != domain.ReasonDebtOverLimit {
		t.Fatalf("online with blocking debt: %v", err)
	}
}

// trust-safety TSD §13.2: a rider's SOS suspends the driver through RiskFlagged with the case
// reference; a redelivery changes nothing; clearing the flag resolves exactly that suspension,
// leaving an ops suspension in place.
func TestRiskFlaggedSuspends(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	id, vid := e.readyDriver(t)
	must[app.Online](t)(e.goOnline(id, vid))
	caseID := uuid.NewString()
	flag := app.RiskFlag{ID: uuid.NewString(), CaseID: caseID, SubjectType: "DRIVER", SubjectID: id, Flag: "SOS_PENDING_REVIEW",
		Action: "SUSPEND_DRIVER", Reason: "SOS_PENDING_REVIEW", At: time.Now()}
	for range 2 {
		if err := e.svc.RiskFlagged(ctx, flag); err != nil {
			t.Fatal(err)
		}
	}
	if n := e.count(t, "SELECT count(*) FROM driver_actions WHERE driver_id = $1 AND action = 'SUSPEND' AND case_id = $2", id, caseID); n != 1 {
		t.Fatalf("%d suspensions", n)
	}
	if snap := must[driverstate.Snapshot](t)(e.state.Get(ctx, id)); snap.State != driverstate.Offline {
		t.Fatalf("suspended driver state %s", snap.State)
	}
	ops, _, err := e.svc.Suspend(ctx, app.ActionRequest{DriverID: id, Reason: "SAFETY_REPORT", Evidence: "RIDER_REPORT", Actor: "ops-1"})
	if err != nil {
		t.Fatal(err)
	}
	flag.Cleared = true
	for range 2 {
		if err := e.svc.RiskFlagged(ctx, flag); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.goOnline(id, vid); reason(err) != domain.ReasonNotActive {
		t.Fatalf("the ops suspension should remain: %v", err)
	}
	if _, st, _ := e.svc.Reactivate(ctx, id, ops.ID, "ops-1"); st != domain.Active {
		t.Fatalf("after the ops reactivation: %s", st)
	}
	if e.count(t, "SELECT count(*) FROM risk_flags_local WHERE flag_id = $1 AND cleared", flag.ID) != 1 {
		t.Fatal("local flag not cleared")
	}
}

// TestCheckLegalName is payments' bank-account name check (PAY-BR-27): only the answer
// leaves driver-supply.
func TestCheckLegalName(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	id, _ := e.onboard(t, domain.Date{Y: 2030, M: time.January, D: 1})
	for holder, want := range map[string]bool{"AMINAH BINTI ALI": true, "Ali Aminah": true, "AMINAH BINTI ABU": false} {
		if got, err := e.svc.CheckLegalName(ctx, id, holder); err != nil || got != want {
			t.Errorf("%q: %v %v, want %v", holder, got, err, want)
		}
	}
	fresh := uuid.NewString()
	if err := e.svc.EnsureDriver(ctx, fresh); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.CheckLegalName(ctx, fresh, "AMINAH"); reason(err) != domain.ReasonLegalNameMissing {
		t.Fatalf("no legal name yet: %v", err)
	}
	if _, err := e.svc.CheckLegalName(ctx, uuid.NewString(), "AMINAH"); reason(err) != domain.ReasonDriverNotFound {
		t.Fatalf("unknown driver: %v", err)
	}
}
