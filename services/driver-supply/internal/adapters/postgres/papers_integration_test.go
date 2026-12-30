package postgres_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/services/driver-supply/content"
	"github.com/h2a26/go/services/driver-supply/internal/app"
	"github.com/h2a26/go/services/driver-supply/internal/domain"
)

// fakePhotos is the bucket in memory; the signed links themselves are devstore's tests.
type fakePhotos struct {
	mu      sync.Mutex
	objects map[string][]byte
	down    bool
}

func (f *fakePhotos) SignPut(_ context.Context, key, _ string, _ int64, _ []byte, ttl time.Duration) (app.SignedURL, error) {
	return app.SignedURL{URL: key, ExpiresAt: time.Now().Add(ttl)}, nil
}

func (f *fakePhotos) SignGet(_ context.Context, key string, ttl time.Duration) (app.SignedURL, error) {
	return app.SignedURL{URL: key, ExpiresAt: time.Now().Add(ttl)}, nil
}

func (f *fakePhotos) Stat(_ context.Context, key string) (int64, []byte, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return 0, nil, false, errors.New("store down")
	}
	b, ok := f.objects[key]
	sum := sha256.Sum256(b)
	return int64(len(b)), sum[:], ok, nil
}

func (f *fakePhotos) Delete(_ context.Context, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.objects, key)
	return nil
}

func (f *fakePhotos) put(key string, b []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.objects[key] = b
}

// upload announces one photo and, unless sent is nil, puts sent in the store.
func (e env) upload(t *testing.T, n app.NewDocument, page string, sent []byte) string {
	t.Helper()
	photo := []byte("photo " + page)
	sum := sha256.Sum256(photo)
	u := app.NewUpload{DriverID: n.DriverID, Kind: n.Kind, Page: page, Size: int64(len(photo)), SHA256: sum[:]}
	if n.Kind.ForVehicle() {
		u.VehicleID = n.VehicleID
	}
	id, link, err := e.svc.CreateUpload(context.Background(), u)
	if err != nil {
		t.Fatal(err)
	}
	if sent != nil {
		e.photos.put(link.URL, sent)
	}
	return id
}

func (e env) pages(t *testing.T, n app.NewDocument) []string {
	t.Helper()
	var ids []string
	for _, p := range n.Kind.Pages() {
		ids = append(ids, e.upload(t, n, p, []byte("photo "+p)))
	}
	return ids
}

// paper sends a paper with its photos.
func (e env) paper(t *testing.T, n app.NewDocument) (domain.Document, error) {
	t.Helper()
	n.UploadIDs = e.pages(t, n)
	return e.svc.SubmitDocument(context.Background(), n)
}

// lesson answers every question right.
func (e env) lesson(t *testing.T, driverID string) {
	t.Helper()
	l := must[content.Training](t)(e.svc.Training("en"))
	answers := map[string]string{}
	for _, q := range l.Questions {
		answers[q.ID] = q.Right
	}
	must[app.DriverView](t)(e.svc.CompleteTraining(context.Background(), driverID, l.Version, answers))
}

func (e env) signedUp(t *testing.T) string {
	t.Helper()
	id := uuid.NewString()
	if err := e.svc.EnsureDriver(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	must[app.DriverView](t)(e.svc.UpsertProfile(context.Background(), app.Profile{DriverID: id, DisplayName: "Siti", City: "KUL",
		LegalName: "Siti binti Omar", ICNumber: fmt.Sprintf("%012d", rand.Int64N(1e12))}))
	return id
}

func (e env) car(t *testing.T, driverID string) (domain.Vehicle, error) {
	t.Helper()
	return e.svc.AddVehicle(context.Background(), app.NewVehicle{DriverID: driverID, Plate: fmt.Sprintf("T %d", rand.IntN(1e8)),
		Make: "Perodua", Model: "Bezza", Colour: "Silver", Year: 2023, Seats: 4})
}

// inReview sends every paper of the driver and the car.
func (e env) inReview(t *testing.T, id, vehicleID string) []domain.Document {
	t.Helper()
	var docs []domain.Document
	for _, k := range domain.Required(vehicleID) {
		n := app.NewDocument{DriverID: id, Kind: k}
		if k.ForVehicle() {
			n.VehicleID = vehicleID
		}
		if k.Tracked() {
			n.ExpiresOn = domain.Today(e.clock.Now()).AddDays(365).String()
		}
		docs = append(docs, must[domain.Document](t)(e.paper(t, n)))
	}
	if v := must[app.DriverView](t)(e.svc.SubmitForReview(context.Background(), id)); v.Driver.Status != domain.InReview {
		t.Fatalf("after submit: %s", v.Driver.Status)
	}
	return docs
}

func (e env) approve(t *testing.T, docs ...domain.Document) {
	t.Helper()
	for _, d := range docs {
		if _, _, err := e.svc.ReviewDocument(context.Background(), app.Review{DocumentID: d.ID, Approve: true, Reviewer: "ops-1"}); err != nil {
			t.Fatal(err)
		}
	}
}

func (e env) status(t *testing.T, id string) domain.Status {
	t.Helper()
	return must[app.DriverView](t)(e.svc.GetDriver(context.Background(), id)).Driver.Status
}

// DRV-BR-11: a paper is its photos: all of them, the driver's own, fresh, and the ones announced.
func TestPhotosOfPapers(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	id, other := e.signedUp(t), e.signedUp(t)
	ic := app.NewDocument{DriverID: id, Kind: domain.MyKad}
	send := func(ids ...string) error {
		n := ic
		n.UploadIDs = ids
		_, err := e.svc.SubmitDocument(ctx, n)
		return err
	}
	front, back := e.upload(t, ic, domain.PageFront, []byte("photo FRONT")), e.upload(t, ic, domain.PageBack, []byte("photo BACK"))
	theirs := e.upload(t, app.NewDocument{DriverID: other, Kind: domain.MyKad}, domain.PageBack, []byte("photo BACK"))
	for name, c := range map[string]struct {
		ids  []string
		want string
	}{
		"no photos":          {nil, domain.ReasonPhotosIncomplete},
		"one side":           {[]string{front}, domain.ReasonPhotosIncomplete},
		"never sent":         {[]string{front, e.upload(t, ic, domain.PageBack, nil)}, domain.ReasonUploadNotFound},
		"another photo":      {[]string{front, e.upload(t, ic, domain.PageBack, []byte("photo BACX"))}, domain.ReasonUploadMismatch},
		"someone else's":     {[]string{front, theirs}, domain.ReasonUploadNotFound},
		"the same one twice": {[]string{front, front}, domain.ReasonUploadNotFound},
	} {
		if err := send(c.ids...); reason(err) != c.want {
			t.Errorf("%s: %v", name, err)
		}
	}
	e.photos.down = true
	if err := send(front, back); apperr.KindOf(err) != apperr.Unavailable {
		t.Errorf("store down: %v", err)
	}
	e.photos.down = false
	if _, _, err := e.svc.CreateUpload(ctx, app.NewUpload{DriverID: id, Kind: domain.Licence, Page: domain.PageBack, Size: 1, SHA256: make([]byte, 32)}); apperr.KindOf(err) != apperr.Invalid {
		t.Errorf("a page the paper does not have: %v", err)
	}
	if _, _, err := e.svc.CreateUpload(ctx, app.NewUpload{DriverID: id, Kind: domain.Licence, Page: domain.PageFront, Size: domain.MaxPhotoBytes + 1, SHA256: make([]byte, 32)}); apperr.KindOf(err) != apperr.Invalid {
		t.Errorf("too large: %v", err)
	}

	n := ic
	n.UploadIDs = []string{back, front}
	doc := must[domain.Document](t)(e.svc.SubmitDocument(ctx, n))
	if err := send(front, back); reason(err) != domain.ReasonUploadNotFound {
		t.Errorf("used twice: %v", err)
	}
	driver, links, err := e.svc.DocumentPhotos(ctx, doc.ID)
	if err != nil || driver != id || len(links) != 2 || links[0].Page != domain.PageFront || links[1].Page != domain.PageBack {
		t.Fatalf("reviewer's links: %s %+v %v", driver, links, err)
	}

	// A new copy replaces the one that waits; a photo nobody used is deleted after a day.
	again := must[domain.Document](t)(e.paper(t, ic))
	if n := e.count(t, `SELECT count(*) FROM documents WHERE driver_id = $1 AND state = 'UPLOADED'`, id); n != 1 {
		t.Fatalf("copies waiting: %d", n)
	}
	e.clock.Advance(26 * time.Hour)
	if err := send(e.upload(t, ic, domain.PageFront, []byte("photo FRONT")), theirs); reason(err) != domain.ReasonUploadNotFound {
		t.Errorf("mixed: %v", err)
	}
	if n, err := e.svc.DeleteUnusedPhotos(ctx); err != nil || n != 3 {
		t.Fatalf("deleted %d, %v; want the unsent, the wrong and the other driver's", n, err)
	}
	if n, err := e.svc.DeleteUnusedPhotos(ctx); err != nil || n != 0 {
		t.Fatalf("second run deleted %d, %v", n, err)
	}
	if _, links, err := e.svc.DocumentPhotos(ctx, again.ID); err != nil || len(links) != 2 {
		t.Fatalf("a used photo was deleted: %+v %v", links, err)
	}
}

// DRV-BR-15 and DRV-BR-02.
func TestRenewalAndSecondCar(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	today := domain.Today(e.clock.Now())
	id, vid := e.onboard(t, today.AddDays(6))
	e.passLiveness(t, id, domain.LivenessPeriodic, "")

	// An early renewal of every paper, even one sent back, leaves the driver on the road.
	var renewed []domain.Document
	for _, k := range []domain.DocKind{domain.Licence, domain.PSV, domain.EVP, domain.Insurance} {
		n := app.NewDocument{DriverID: id, Kind: k, VehicleID: vid, ExpiresOn: today.AddDays(370).String()}
		renewed = append(renewed, must[domain.Document](t)(e.paper(t, n)))
	}
	if o, err := e.goOnline(id, vid); err != nil || o.SessionID == "" {
		t.Fatalf("online while the renewals are checked: %v", err)
	}
	if _, _, err := e.svc.ReviewDocument(ctx, app.Review{DocumentID: renewed[3].ID, Reason: "a blurry one", Reviewer: "ops-1"}); reason(err) != domain.ReasonUnknownReason {
		t.Fatalf("a reason in the reviewer's own words: %v", err)
	}
	if _, _, err := e.svc.ReviewDocument(ctx, app.Review{DocumentID: renewed[3].ID, Reason: "BLURRY", Reviewer: "ops-1"}); err != nil {
		t.Fatal(err)
	}
	e.approve(t, renewed[:3]...)
	if s := e.status(t, id); s != domain.Active {
		t.Fatalf("after a renewal was sent back: %s", s)
	}

	// A second car; then the first car's insurance runs out: offline, not suspended.
	second := must[domain.Vehicle](t)(e.car(t, id))
	var docs []domain.Document
	for _, k := range domain.VehicleKinds {
		n := app.NewDocument{DriverID: id, Kind: k, VehicleID: second.ID}
		if k.Tracked() {
			n.ExpiresOn = today.AddDays(365).String()
		}
		docs = append(docs, must[domain.Document](t)(e.paper(t, n)))
	}
	e.approve(t, docs...)
	if v := must[app.DriverView](t)(e.svc.GetDriver(ctx, id)); v.Driver.ActiveVehicleID != vid {
		t.Fatal("a second car took the place of the one in use")
	}
	e.clock.Advance(6 * 24 * time.Hour)
	r := must[app.ExpiryResult](t)(e.svc.ExpireDocuments(ctx))
	v := must[app.DriverView](t)(e.svc.GetDriver(ctx, id))
	if r.Expired != 1 || r.Suspended != 0 || v.Driver.Status != domain.Active || v.Driver.ActiveVehicleID != second.ID {
		t.Fatalf("the first car's insurance ran out: %+v, %s, active car second=%v", r, v.Driver.Status, v.Driver.ActiveVehicleID == second.ID)
	}
	if st := must[app.OnlineStatus](t)(e.svc.GetOnlineStatus(ctx, id)); st.Online {
		t.Fatal("still online with a car without insurance")
	}
	e.passLiveness(t, id, domain.LivenessPeriodic, "")
	if _, err := e.goOnline(id, vid); reason(err) != domain.ReasonDocumentExpired && reason(err) != domain.ReasonVehicleNotEligible {
		t.Fatalf("online with the first car: %v", err)
	}
	if o, err := e.goOnline(id, second.ID); err != nil || o.SessionID == "" {
		t.Fatalf("online with the second car: %v", err)
	}
}

// DRV-BR-18: before approval a new car replaces the one before; a plate in use is refused.
func TestOneCarWhileSigningUp(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	id := e.signedUp(t)
	wrong := must[domain.Vehicle](t)(e.car(t, id))
	right := must[domain.Vehicle](t)(e.car(t, id))
	v := must[app.DriverView](t)(e.svc.GetDriver(ctx, id))
	if v.Driver.ActiveVehicleID != right.ID {
		t.Fatal("the corrected car is not the one in use")
	}
	if _, _, err := e.svc.CreateUpload(ctx, app.NewUpload{DriverID: id, VehicleID: wrong.ID, Kind: domain.Insurance, Page: domain.PageFront, Size: 1, SHA256: make([]byte, 32)}); reason(err) != domain.ReasonVehicleNotFound {
		t.Fatalf("a paper for the car that was replaced: %v", err)
	}
	busy, _ := e.onboard(t, domain.Today(e.clock.Now()).AddDays(365))
	taken := must[[]domain.Vehicle](t)(e.svc.ListVehicles(ctx, busy))[0].Plate
	if _, err := e.svc.AddVehicle(ctx, app.NewVehicle{DriverID: id, Plate: taken, Make: "Perodua", Model: "Myvi", Colour: "Red", Year: 2020, Seats: 4}); reason(err) != domain.ReasonPlateTaken {
		t.Fatalf("a plate on another account: %v", err)
	}
	if v := must[app.DriverView](t)(e.svc.GetDriver(ctx, id)); v.Driver.ActiveVehicleID != right.ID {
		t.Fatal("a refused plate changed the car")
	}
}

// DRV-BR-16.
func TestLessonAndTerms(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	id := e.signedUp(t)
	l := must[content.Training](t)(e.svc.Training("zh"))
	if _, err := e.svc.CompleteTraining(ctx, id, l.Version, map[string]string{l.Questions[0].ID: l.Questions[0].Right}); reason(err) != domain.ReasonQuizNotPassed {
		t.Fatalf("one answer: %v", err)
	}
	if _, err := e.svc.CompleteTraining(ctx, id, "2020-01", nil); reason(err) != domain.ReasonTrainingOutdated {
		t.Fatalf("an old lesson: %v", err)
	}
	e.lesson(t, id)
	if _, err := e.svc.AcceptTerms(ctx, id, "2020-01"); reason(err) != domain.ReasonTermsOutdated {
		t.Fatalf("old terms: %v", err)
	}
	p := domain.DefaultParams()
	if err := app.ValidateParams(p); err != nil {
		t.Fatal(err)
	}
	if p.TermsVersion = "2099-01"; app.ValidateParams(p) == nil {
		t.Fatal("terms without a text were accepted")
	}
}

// DRV-BR-13: once, in time, decided by someone else, and an upheld one undoes the action.
func TestAppeals(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	id, _ := e.readyDriver(t)
	stop := func(kind string) domain.Action {
		t.Helper()
		r := app.ActionRequest{DriverID: id, Reason: "CANCELLATIONS", Evidence: "TRIP_RECORDS", Actor: "agent"}
		if kind == "deactivate" {
			return must[domain.Action](t)(e.svc.Deactivate(ctx, r))
		}
		a, _, err := e.svc.Suspend(ctx, r)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	appeal := func() app.OpenAppeal {
		t.Helper()
		open := must[[]app.OpenAppeal](t)(e.svc.ListAppeals(ctx, 10))
		if len(open) != 1 {
			t.Fatalf("open appeals: %+v", open)
		}
		return open[0]
	}
	if _, _, err := e.svc.Suspend(ctx, app.ActionRequest{DriverID: id, Reason: "he was rude", Evidence: "TRIP_RECORDS", Actor: "agent"}); reason(err) != domain.ReasonUnknownReason {
		t.Fatalf("an agent's own words as the reason: %v", err)
	}

	first := stop("suspend")
	v := must[app.DriverView](t)(e.svc.SubmitAppeal(ctx, id, first.ID, "  The riders did not come.  "))
	if ap := v.Appeals[first.ID]; ap.State != domain.AppealOpen || len(v.Open) != 1 {
		t.Fatalf("the driver sees: %+v", v)
	}
	if _, err := e.svc.SubmitAppeal(ctx, id, first.ID, "again"); reason(err) != domain.ReasonAppealExists {
		t.Fatalf("a second appeal: %v", err)
	}
	o := appeal()
	if o.Text != "The riders did not come." || o.Action.Reason != "CANCELLATIONS" || o.Action.Actor != "agent" {
		t.Fatalf("the lead sees: %+v", o)
	}
	if n := e.count(t, `SELECT count(*) FROM appeals WHERE position('riders'::bytea in text_enc) > 0`); n != 0 {
		t.Fatal("the driver's words are stored in the clear")
	}
	if _, _, err := e.svc.DecideAppeal(ctx, app.Decision{AppealID: o.Appeal.ID, Uphold: true, Note: "fine", Actor: "agent"}); reason(err) != domain.ReasonAppealOwnAction {
		t.Fatalf("decided by the person who took the action: %v", err)
	}
	ap, st, err := e.svc.DecideAppeal(ctx, app.Decision{AppealID: o.Appeal.ID, Note: "nine cancels in a day", Actor: "lead"})
	if err != nil || ap.State != domain.AppealRefused || st != domain.Suspended {
		t.Fatalf("refused: %+v %s %v", ap, st, err)
	}
	if v := must[app.DriverView](t)(e.svc.GetDriver(ctx, id)); v.Appeals[first.ID].State != domain.AppealRefused || v.Appeals[first.ID].DecidedAt.IsZero() {
		t.Fatalf("the driver does not see the answer: %+v", v.Appeals)
	}

	// Deactivated on top of it; the appeal is upheld, and the suspension still stands.
	second := stop("deactivate")
	must[app.DriverView](t)(e.svc.SubmitAppeal(ctx, id, second.ID, ""))
	if _, st, err := e.svc.DecideAppeal(ctx, app.Decision{AppealID: appeal().Appeal.ID, Uphold: true, Note: "too hard", Actor: "lead"}); err != nil || st != domain.Suspended {
		t.Fatalf("upheld deactivation: %s %v", st, err)
	}
	if _, st, err := e.svc.Reactivate(ctx, id, first.ID, "lead"); err != nil || st != domain.Active {
		t.Fatalf("reactivated: %s %v", st, err)
	}

	// Too late, and an unknown action.
	third := stop("suspend")
	e.clock.Advance(domain.DefaultParams().AppealWindow)
	if _, err := e.svc.SubmitAppeal(ctx, id, third.ID, ""); reason(err) != domain.ReasonAppealClosed {
		t.Fatalf("after the last day: %v", err)
	}
	if _, err := e.svc.SubmitAppeal(ctx, id, uuid.NewString(), ""); reason(err) != domain.ReasonActionNotFound {
		t.Fatalf("an unknown action: %v", err)
	}
}

// A safety case's suspension ends in the case; clearing the flag also answers the appeal.
func TestAppealOfASafetyHold(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	id, _ := e.readyDriver(t)
	flag := app.RiskFlag{ID: uuid.NewString(), CaseID: uuid.NewString(), SubjectType: "DRIVER", SubjectID: id, Flag: "UNDER_REVIEW",
		Action: "SUSPEND_DRIVER", Reason: "typed by an agent", At: e.clock.Now()}
	if err := e.svc.RiskFlagged(ctx, flag); err != nil {
		t.Fatal(err)
	}
	v := must[app.DriverView](t)(e.svc.GetDriver(ctx, id))
	if v.Driver.Status != domain.Suspended || v.Open[0].Reason != domain.ReasonOther {
		t.Fatalf("held: %s %+v", v.Driver.Status, v.Open)
	}
	must[app.DriverView](t)(e.svc.SubmitAppeal(ctx, id, v.Open[0].ID, "It was a mistake"))
	o := must[[]app.OpenAppeal](t)(e.svc.ListAppeals(ctx, 10))[0]
	if _, _, err := e.svc.DecideAppeal(ctx, app.Decision{AppealID: o.Appeal.ID, Uphold: true, Note: "ok", Actor: "lead"}); reason(err) != domain.ReasonSafetyCaseOpen {
		t.Fatalf("upheld outside the case: %v", err)
	}
	flag.Cleared, flag.At = true, e.clock.Now().Add(time.Minute)
	if err := e.svc.RiskFlagged(ctx, flag); err != nil {
		t.Fatal(err)
	}
	if s := e.status(t, id); s != domain.Active {
		t.Fatalf("cleared: %s", s)
	}
	if n := e.count(t, `SELECT count(*) FROM appeals WHERE id = $1 AND state = 'UPHELD'`, o.Appeal.ID); n != 1 {
		t.Fatal("the appeal was left open")
	}
}

// DRV-BR-14.
func TestNotAccepted(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	id := e.signedUp(t)
	old := must[domain.Vehicle](t)(e.car(t, id))
	r := app.ActionRequest{DriverID: id, Reason: domain.ReasonVehicleTooOld, Evidence: "DOCUMENT", Actor: "ops-1"}
	if _, err := e.svc.RejectDriver(ctx, r); err == nil {
		t.Fatal("refused before review")
	}
	docs := e.inReview(t, id, old.ID)
	e.approve(t, docs[0])
	must[domain.Action](t)(e.svc.RejectDriver(ctx, r))
	v := must[app.DriverView](t)(e.svc.GetDriver(ctx, id))
	if v.Driver.Status != domain.Rejected || len(v.Open) != 1 || v.Open[0].Reason != domain.ReasonVehicleTooOld {
		t.Fatalf("the driver sees: %+v", v)
	}
	if _, _, err := e.svc.CreateUpload(ctx, app.NewUpload{DriverID: id, Kind: domain.MyKad, Page: domain.PageFront, Size: 1, SHA256: make([]byte, 32)}); err == nil {
		t.Fatal("a refused driver sent a paper")
	}
}

// With another car, a refusal about the car opens again; another refusal is appealed.
func TestAfterARefusal(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	id := e.signedUp(t)
	old := must[domain.Vehicle](t)(e.car(t, id))
	e.inReview(t, id, old.ID)
	r := app.ActionRequest{DriverID: id, Reason: domain.ReasonVehicleTooOld, Evidence: "DOCUMENT", Actor: "ops-1"}
	must[domain.Action](t)(e.svc.RejectDriver(ctx, r))
	next := must[domain.Vehicle](t)(e.car(t, id))
	v := must[app.DriverView](t)(e.svc.GetDriver(ctx, id))
	if v.Driver.Status != domain.DocumentsPending || v.Driver.ActiveVehicleID != next.ID || len(v.Open) != 0 {
		t.Fatalf("with another car: %+v", v)
	}
	docs := e.inReview(t, id, next.ID)

	r.Reason = "NOT_ELIGIBLE"
	a := must[domain.Action](t)(e.svc.RejectDriver(ctx, r))
	if _, err := e.car(t, id); err == nil {
		t.Fatal("a car does not solve this refusal")
	}
	must[app.DriverView](t)(e.svc.SubmitAppeal(ctx, id, a.ID, "Please look again"))
	o := must[[]app.OpenAppeal](t)(e.svc.ListAppeals(ctx, 10))[0]
	if _, st, err := e.svc.DecideAppeal(ctx, app.Decision{AppealID: o.Appeal.ID, Uphold: true, Note: "eligible", Actor: "lead"}); err != nil || st != domain.DocumentsPending {
		t.Fatalf("upheld: %s %v", st, err)
	}
	if v := must[app.DriverView](t)(e.svc.SubmitForReview(ctx, id)); v.Driver.Status != domain.InReview {
		t.Fatalf("sent again: %s", v.Driver.Status)
	}
	e.approve(t, docs...)
	if s := e.status(t, id); s != domain.Approved {
		t.Fatalf("approved: %s", s)
	}
}

// Someone who signed up again keeps the new account: the old one is not opened as well.
func TestUpheldDeactivationWithANewAccount(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	id, _ := e.onboard(t, domain.Today(e.clock.Now()).AddDays(365))
	a := must[domain.Action](t)(e.svc.Deactivate(ctx, app.ActionRequest{DriverID: id, Reason: "OTHER", Evidence: "DOCUMENT", Actor: "agent"}))
	must[app.DriverView](t)(e.svc.SubmitAppeal(ctx, id, a.ID, ""))
	if _, err := e.pool.Exec(ctx, `INSERT INTO drivers (id, status, ic_bidx, created_at, updated_at)
		SELECT $2, 'DOCUMENTS_PENDING', ic_bidx, now(), now() FROM drivers WHERE id = $1`, id, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	o := must[[]app.OpenAppeal](t)(e.svc.ListAppeals(ctx, 10))[0]
	if _, _, err := e.svc.DecideAppeal(ctx, app.Decision{AppealID: o.Appeal.ID, Uphold: true, Note: "ok", Actor: "lead"}); reason(err) != domain.ReasonICTaken {
		t.Fatalf("two open accounts for one person: %v", err)
	}
	if e.status(t, id) != domain.Deactivated {
		t.Fatal("a refused decision changed the account")
	}
}
