package app

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	supplyv1 "github.com/h2a26/go/gen/rh/driversupply/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/services/driver-supply/content"
	"github.com/h2a26/go/services/driver-supply/internal/domain"
)

// EnsureDriver creates the SIGNED_UP profile for a new driver account (identity's
// AccountCreated); repeated deliveries are no-ops.
func (s *Service) EnsureDriver(ctx context.Context, id string) error {
	return s.Store.Tx(ctx, func(tx Tx) error {
		created, err := tx.CreateDriver(ctx, id, s.now())
		if created {
			slog.InfoContext(ctx, "driver profile created", "driver_id", id)
		}
		return err
	})
}

// Profile is UpsertProfile's input.
type Profile struct {
	DriverID, DisplayName, City, LegalName, ICNumber string
}

// UpsertProfile records the profile; legal name and IC only before approval.
func (s *Service) UpsertProfile(ctx context.Context, p Profile) (DriverView, error) {
	ic := strings.NewReplacer("-", "", " ", "").Replace(p.ICNumber)
	if p.ICNumber != "" && (len(ic) != 12 || strings.Trim(ic, "0123456789") != "") {
		return DriverView{}, apperr.New(apperr.Invalid, "", "ic_number must be a 12-digit MyKad number")
	}
	city := strings.ToUpper(p.City)
	if city != "" && (len(city) != 3 || strings.Trim(city, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") != "") {
		return DriverView{}, apperr.New(apperr.Invalid, "", "city is a three-letter city code")
	}
	var v DriverView
	err := s.Store.Tx(ctx, func(tx Tx) error {
		d, err := tx.Driver(ctx, p.DriverID, true)
		if err != nil {
			return err
		}
		if p.DisplayName != "" {
			d.DisplayName = p.DisplayName
		}
		if city != "" {
			d.City = city
		}
		if p.LegalName != "" || ic != "" {
			if d.Status != domain.SignedUp && d.Status != domain.DocumentsPending {
				return illegal("legal name and IC can change only before review; contact support")
			}
			if p.LegalName == "" || ic == "" {
				return apperr.New(apperr.Invalid, "", "legal_name and ic_number go together")
			}
			nameEnc, err := s.Crypto.Seal([]byte(p.LegalName), "legal_name/"+d.ID)
			if err != nil {
				return err
			}
			icEnc, err := s.Crypto.Seal([]byte(ic), "ic/"+d.ID)
			if err != nil {
				return err
			}
			if err := tx.SetIdentity(ctx, d.ID, nameEnc, icEnc, s.Crypto.Index("ic-bidx", ic)); err != nil {
				return err
			}
			d.ProfileComplete = true
		}
		return s.advance(ctx, tx, &d, &v)
	})
	return v, err
}

// advance applies the automatic onboarding transitions, saves the driver and fills v.
func (s *Service) advance(ctx context.Context, tx Tx, d *domain.Driver, v *DriverView) error {
	now := s.now()
	docs, err := tx.Documents(ctx, d.ID)
	if err != nil {
		return err
	}
	before := d.Status
	d.Status = domain.Advance(*d, domain.DocFacts(docs, d.ActiveVehicleID, domain.Today(now)), s.params())
	if d.Status != before {
		slog.InfoContext(ctx, "driver status changed", "driver_id", d.ID, "from", string(before), "to", string(d.Status))
		if d.Status == domain.Active {
			if d.ActivatedAt.IsZero() {
				d.ActivatedAt = now
			}
			if err := tx.Publish(ctx, Event{d.ID, &supplyv1.DriverApproved{DriverId: d.ID, City: d.City, AtMs: now.UnixMilli()}}); err != nil {
				return err
			}
		}
	}
	if err := tx.UpdateDriver(ctx, *d, now); err != nil {
		return err
	}
	nv, err := view(ctx, tx, d.ID, false)
	*v = nv
	return err
}

// NewVehicle is AddVehicle's input.
type NewVehicle struct {
	DriverID, Plate, Make, Model, Colour string
	// ModelID and ColourCode come from the catalog and the colour list (SVC-FR-04). Make
	// and Model are then taken from the catalog; without a model ID they are the driver's
	// "not listed" text.
	ModelID, ColourCode string
	Year, Seats         int
}

// AddVehicle records a vehicle as PENDING; it becomes ACTIVE when its documents are
// approved. The first vehicle becomes the driver's active vehicle. Before approval a new car
// replaces the one before it (DRV-BR-18), and it reopens a refusal that was about the car
// (DRV-BR-14).
func (s *Service) AddVehicle(ctx context.Context, n NewVehicle) (domain.Vehicle, error) {
	plate, ok := domain.NormalizePlate(n.Plate)
	if !ok {
		return domain.Vehicle{}, apperr.New(apperr.Invalid, "", "plate must be 2–10 letters and digits")
	}
	if n.ColourCode != "" && !domain.ValidColour(n.ColourCode) {
		return domain.Vehicle{}, apperr.New(apperr.Invalid, "", "colour must be one of the colour list")
	}
	colour := n.Colour
	if colour == "" {
		colour = domain.ColourName(n.ColourCode)
	}
	if colour == "" {
		return domain.Vehicle{}, apperr.New(apperr.Invalid, "", "colour is required")
	}
	if n.ModelID == "" && (n.Make == "" || n.Model == "" || n.Seats <= 0) {
		// "Not listed" (SVC-FR-04): the driver types make, model and seats; ops adds the model.
		return domain.Vehicle{}, apperr.New(apperr.Invalid, "", "choose a model, or give make, model and seats")
	}
	now := s.now()
	v := domain.Vehicle{ID: uuid.NewString(), DriverID: n.DriverID, Plate: plate, Make: n.Make, Model: n.Model,
		Colour: colour, ModelID: n.ModelID, ColourCode: n.ColourCode, Year: n.Year, Seats: n.Seats, State: domain.VehiclePending}
	var mc *maskChange
	err := s.Store.Tx(ctx, func(tx Tx) error {
		d, err := tx.Driver(ctx, n.DriverID, true)
		if err != nil {
			return err
		}
		if taken, err := tx.PlateActive(ctx, plate, d.ID); err != nil {
			return err
		} else if taken {
			return apperr.New(apperr.AlreadyExists, domain.ReasonPlateTaken, "this plate is active on another account")
		}
		if err := s.beforeCar(ctx, tx, &d, plate, now); err != nil {
			return err
		}
		var model *domain.VehicleModel
		if n.ModelID != "" {
			m, ok, err := tx.VehicleModel(ctx, n.ModelID)
			if err != nil {
				return err
			}
			if !ok {
				return apperr.New(apperr.Invalid, ReasonUnknownModel, "unknown vehicle model")
			}
			if v.Seats == 0 && len(m.SeatOptions) == 1 {
				v.Seats = m.SeatOptions[0]
			}
			if !slices.Contains(m.SeatOptions, v.Seats) {
				return apperr.New(apperr.Invalid, "", "seats do not match the model")
			}
			v.Make, v.Model, model = m.Make, m.Model, &m
			v.PictureKey = domain.PictureKey(&m, v.ColourCode)
		}
		rules := s.rules()
		v.Tiers, v.RulesVersion = domain.CarTiers(rules.For(d.City), s.types(), v.Facts(model), domain.Today(now)), rules.Ref
		if err := tx.InsertVehicle(ctx, v); err != nil {
			return err
		}
		if d.ActiveVehicleID == "" {
			d.ActiveVehicleID = v.ID
			if err := tx.UpdateDriver(ctx, d, now); err != nil {
				return err
			}
		}
		_, mc, err = s.assess(ctx, tx, d, false, now)
		return err
	})
	if err == nil {
		s.applyMask(ctx, mc)
	}
	return v, err
}

// beforeCar makes room for a new car: see AddVehicle.
func (s *Service) beforeCar(ctx context.Context, tx Tx, d *domain.Driver, plate string, now time.Time) error {
	switch d.Status {
	case domain.Deactivated:
		return illegal("account is closed")
	case domain.Rejected:
		acts, err := tx.Actions(ctx, d.ID)
		if err != nil {
			return err
		}
		open := domain.Standing(acts)
		if len(open) != 1 || !domain.CarReason(open[0].Reason) {
			return illegal("account is closed")
		}
		if _, err := s.undo(ctx, tx, d, acts, open[0], "driver", "another car", now); err != nil {
			return err
		}
	}
	vs, err := tx.Vehicles(ctx, d.ID)
	if err != nil {
		return err
	}
	replace := d.Status == domain.SignedUp || d.Status == domain.DocumentsPending
	for _, v := range vs {
		switch {
		case v.State == domain.VehicleInactive:
		case replace:
			if err := tx.SetVehicleState(ctx, v.ID, domain.VehicleInactive); err != nil {
				return err
			}
			if d.ActiveVehicleID == v.ID {
				d.ActiveVehicleID = ""
			}
		case v.Plate == plate:
			return apperr.New(apperr.AlreadyExists, domain.ReasonPlateTaken, "this car is already on your account")
		}
	}
	return nil
}

// ListVehicles lists a driver's vehicles.
func (s *Service) ListVehicles(ctx context.Context, driverID string) ([]domain.Vehicle, error) {
	var vs []domain.Vehicle
	err := s.Store.Tx(ctx, func(tx Tx) (err error) {
		if _, err = tx.Driver(ctx, driverID, false); err != nil {
			return err
		}
		if vs, err = tx.Vehicles(ctx, driverID); err != nil {
			return err
		}
		for i := range vs {
			if vs[i].PictureKey, err = s.pictureKey(ctx, tx, vs[i]); err != nil {
				return err
			}
		}
		return nil
	})
	return vs, err
}

// pictureKey is a vehicle's car picture (SVC-FR-08).
func (s *Service) pictureKey(ctx context.Context, tx Tx, v domain.Vehicle) (string, error) {
	if v.ModelID == "" {
		return "", nil
	}
	m, ok, err := tx.VehicleModel(ctx, v.ModelID)
	if err != nil || !ok {
		return "", err
	}
	return domain.PictureKey(&m, v.ColourCode), nil
}

// NewDocument is SubmitDocument's input.
type NewDocument struct {
	DriverID, VehicleID, Number string
	Kind                        domain.DocKind
	ExpiresOn                   string
	UploadIDs                   []string // one photo per page, from CreateUpload
}

// SubmitDocument records a paper for review, from its uploaded photos (TSD §5.8). The paper
// in use counts until the new one is approved (DRV-BR-15).
func (s *Service) SubmitDocument(ctx context.Context, n NewDocument) (domain.Document, error) {
	now := s.now()
	if !n.Kind.Known() {
		return domain.Document{}, apperr.New(apperr.Invalid, "", "unknown document kind")
	}
	d := domain.Document{ID: uuid.NewString(), DriverID: n.DriverID, Kind: n.Kind, State: domain.DocUploaded, CreatedAt: now}
	if n.Kind.Tracked() {
		exp, ok := domain.ParseDate(n.ExpiresOn)
		if !ok || !domain.Today(now).Before(exp) {
			return domain.Document{}, apperr.New(apperr.Invalid, "", "expires_on must be a future date (YYYY-MM-DD)")
		}
		d.ExpiresOn = exp
	}
	if err := s.uploaded(ctx, n); err != nil {
		return domain.Document{}, err
	}
	err := s.Store.Tx(ctx, func(tx Tx) error {
		vehicleID, err := s.paperOf(ctx, tx, n.DriverID, n.VehicleID, n.Kind)
		if err != nil {
			return err
		}
		d.VehicleID = vehicleID
		var numEnc []byte
		if n.Number != "" {
			if numEnc, err = s.Crypto.Seal([]byte(n.Number), "doc_number/"+d.ID); err != nil {
				return err
			}
		}
		if err := tx.SupersedeWaiting(ctx, d); err != nil {
			return err
		}
		if err := tx.InsertDocument(ctx, d, numEnc); err != nil {
			return err
		}
		ok, err := tx.UsePhotos(ctx, d.ID, d.DriverID, n.UploadIDs)
		if err == nil && !ok {
			return uploadMissing()
		}
		return err
	})
	return d, err
}

func vehicleOf(ctx context.Context, tx Tx, driverID, vehicleID string) (domain.Vehicle, error) {
	vs, err := tx.Vehicles(ctx, driverID)
	if err != nil {
		return domain.Vehicle{}, err
	}
	for _, v := range vs {
		if v.ID == vehicleID {
			return v, nil
		}
	}
	return domain.Vehicle{}, apperr.New(apperr.NotFound, domain.ReasonVehicleNotFound, "vehicle not found")
}

// SubmitForReview moves a driver whose required documents are all uploaded to IN_REVIEW.
func (s *Service) SubmitForReview(ctx context.Context, driverID string) (DriverView, error) {
	var v DriverView
	err := s.Store.Tx(ctx, func(tx Tx) error {
		d, err := tx.Driver(ctx, driverID, true)
		if err != nil {
			return err
		}
		if d.Status != domain.DocumentsPending {
			return illegal("only a driver with documents pending can submit for review")
		}
		if d.ActiveVehicleID == "" {
			return apperr.New(apperr.FailedPrecondition, domain.ReasonDocumentsIncomplete, "add a vehicle first")
		}
		docs, err := tx.Documents(ctx, driverID)
		if err != nil {
			return err
		}
		if f := domain.DocFacts(docs, d.ActiveVehicleID, domain.Today(s.now())); len(f.Missing) > 0 {
			kinds := make([]string, len(f.Missing))
			for i, k := range f.Missing {
				kinds[i] = string(k)
			}
			return apperr.New(apperr.FailedPrecondition, domain.ReasonDocumentsIncomplete, "missing: "+strings.Join(kinds, ", "))
		}
		d.Status = domain.InReview
		return s.advance(ctx, tx, &d, &v)
	})
	return v, err
}

// Training is the current lesson with its questions (DRV-BR-16).
func (s *Service) Training(lang string) (content.Training, error) {
	return content.ReadTraining(content.LatestTraining(), lang)
}

// ValidateParams checks the parameters, and that the terms they name have a text, so nobody
// is asked to agree to an empty page.
func ValidateParams(p domain.Params) error {
	if err := p.Validate(); err != nil {
		return err
	}
	_, err := content.ReadTerms(p.TermsVersion, content.Default)
	return err
}

// Terms are the current terms.
func (s *Service) Terms(lang string) (content.Terms, error) {
	return content.ReadTerms(s.params().TermsVersion, lang)
}

// CompleteTraining marks the answers, question ID to option ID, and records the lesson when
// all are right (DRV-FR-03, DRV-BR-16).
func (s *Service) CompleteTraining(ctx context.Context, driverID, version string, answers map[string]string) (DriverView, error) {
	t, err := s.Training(content.Default)
	if err != nil {
		return DriverView{}, err
	}
	if version != t.Version {
		return DriverView{}, apperr.New(apperr.FailedPrecondition, domain.ReasonTrainingOutdated, "the lesson's version is "+t.Version)
	}
	if !t.Passed(answers) {
		return DriverView{}, apperr.New(apperr.FailedPrecondition, domain.ReasonQuizNotPassed, "every question needs its right answer")
	}
	return s.update(ctx, driverID, func(d *domain.Driver) error {
		if d.TrainingDoneAt.IsZero() {
			d.TrainingDoneAt, d.TrainingVersion = s.now(), version
		}
		return nil
	})
}

// AcceptTerms records the current terms version.
func (s *Service) AcceptTerms(ctx context.Context, driverID, version string) (DriverView, error) {
	return s.update(ctx, driverID, func(d *domain.Driver) error {
		if version != s.params().TermsVersion {
			return apperr.New(apperr.FailedPrecondition, domain.ReasonTermsOutdated, "terms version is not current: "+s.params().TermsVersion)
		}
		d.TermsVersion = version
		return nil
	})
}

func (s *Service) update(ctx context.Context, driverID string, fn func(*domain.Driver) error) (DriverView, error) {
	var v DriverView
	err := s.Store.Tx(ctx, func(tx Tx) error {
		d, err := tx.Driver(ctx, driverID, true)
		if err != nil {
			return err
		}
		if err := fn(&d); err != nil {
			return err
		}
		return s.advance(ctx, tx, &d, &v)
	})
	return v, err
}

// Review is ReviewDocument's input.
type Review struct {
	DocumentID, Reason, Reviewer string
	Approve                      bool
}

// ReviewDocument approves or rejects an uploaded document, then applies what follows:
// a vehicle with all its documents approved becomes ACTIVE, the driver's onboarding
// advances, and a driver suspended only for expired documents is reactivated once
// every document is valid again (TSD §5.4).
func (s *Service) ReviewDocument(ctx context.Context, r Review) (domain.Document, domain.Status, error) {
	now := s.now()
	var doc domain.Document
	var status domain.Status
	err := s.Store.Tx(ctx, func(tx Tx) error {
		d0, err := tx.Document(ctx, r.DocumentID)
		if err != nil {
			return err
		}
		drv, err := tx.Driver(ctx, d0.DriverID, true) // the driver lock serialises every document change
		if err != nil {
			return err
		}
		if doc, err = tx.Document(ctx, r.DocumentID); err != nil {
			return err
		}
		if doc.State != domain.DocUploaded {
			return apperr.New(apperr.FailedPrecondition, "", "document already reviewed")
		}
		if r.Approve {
			doc.State = domain.DocApproved
			if doc.Kind.Tracked() && !domain.Today(now).Before(doc.ExpiresOn) {
				return apperr.New(apperr.FailedPrecondition, domain.ReasonDocumentExpired, "document has expired")
			}
		} else {
			if !slices.Contains(domain.DocumentReasons, r.Reason) {
				return apperr.New(apperr.Invalid, domain.ReasonUnknownReason, "a rejection needs a reason_code on the FSD's list")
			}
			doc.State, doc.RejectReason = domain.DocRejected, r.Reason
		}
		if err := tx.SetDocumentState(ctx, doc.ID, doc.State, doc.RejectReason, r.Reviewer); err != nil {
			return err
		}
		if r.Approve {
			if err := tx.SupersedeOthers(ctx, doc); err != nil {
				return err
			}
		}
		docs, err := tx.Documents(ctx, drv.ID)
		if err != nil {
			return err
		}
		day := domain.Today(now)
		if doc.VehicleID != "" && r.Approve {
			if err := activateVehicle(ctx, tx, &drv, doc.VehicleID, docs, day, now); err != nil {
				return err
			}
		}
		if drv.Status == domain.Suspended {
			if err := s.reactivateIfOnlyExpiry(ctx, tx, drv, docs, now); err != nil {
				return err
			}
			drv, err = tx.Driver(ctx, drv.ID, false)
			if err != nil {
				return err
			}
		}
		var v DriverView
		if err := s.advance(ctx, tx, &drv, &v); err != nil {
			return err
		}
		status = drv.Status
		return nil
	})
	if err == nil {
		slog.InfoContext(ctx, "document reviewed", "driver_id", doc.DriverID, "document_id", doc.ID, "kind", string(doc.Kind),
			"approved", r.Approve, "driver_status", string(status))
	}
	return doc, status, err
}

// activateVehicle moves a PENDING vehicle to ACTIVE when all its documents are approved
// and valid. It becomes the driver's active vehicle when the one they have cannot be used.
func activateVehicle(ctx context.Context, tx Tx, d *domain.Driver, vehicleID string, docs []domain.Document, day domain.Date, now time.Time) error {
	v, err := vehicleOf(ctx, tx, d.ID, vehicleID)
	if err != nil || v.State != domain.VehiclePending {
		return err
	}
	cur := domain.Current(docs, vehicleID, day)
	for _, k := range domain.VehicleKinds {
		if d, ok := cur[k]; !ok || !d.ValidOn(day) {
			return nil
		}
	}
	if err := tx.SetVehicleState(ctx, vehicleID, domain.VehicleActive); err != nil || d.ActiveVehicleID == vehicleID {
		return err
	}
	if cur, err := vehicleOf(ctx, tx, d.ID, d.ActiveVehicleID); err == nil && cur.State == domain.VehicleActive {
		return nil
	}
	d.ActiveVehicleID = vehicleID
	return tx.UpdateDriver(ctx, *d, now)
}

// reactivateIfOnlyExpiry resolves DOCUMENT_EXPIRED suspensions once every document is
// valid, when they are the only open suspensions.
func (s *Service) reactivateIfOnlyExpiry(ctx context.Context, tx Tx, d domain.Driver, docs []domain.Document, now time.Time) error {
	acts, err := tx.Actions(ctx, d.ID)
	if err != nil {
		return err
	}
	open := domain.OpenSuspensions(acts)
	for _, a := range open {
		if a.Reason != domain.SuspendDocumentExpired {
			return nil
		}
	}
	if len(open) == 0 || !domain.DocFacts(docs, d.ActiveVehicleID, domain.Today(now)).AllApproved {
		return nil
	}
	for _, a := range open {
		if _, err := s.reactivate(ctx, tx, d, a.ID, "system", now); err != nil {
			return err
		}
	}
	return nil
}

// CheckLegalName says whether a bank's account-holder name is the driver's legal name
// (payments, PAY-BR-27). Only the answer leaves the service.
func (s *Service) CheckLegalName(ctx context.Context, driverID, holder string) (bool, error) {
	var enc []byte
	err := s.Store.Tx(ctx, func(tx Tx) error {
		var err error
		enc, err = tx.LegalName(ctx, driverID)
		return err
	})
	if err != nil {
		return false, err
	}
	if enc == nil {
		return false, apperr.New(apperr.FailedPrecondition, domain.ReasonLegalNameMissing, "the driver has not given a legal name")
	}
	name, err := s.Crypto.Open(enc, "legal_name/"+driverID)
	if err != nil {
		return false, err
	}
	return domain.SameName(string(name), holder), nil
}
