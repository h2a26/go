package domain

import "time"

// DocKind is a document type (FSD §1 "Required documents", pending REG-02).
type DocKind string

const (
	MyKad        DocKind = "MYKAD"
	Licence      DocKind = "LICENCE"
	PSV          DocKind = "PSV"
	VehReg       DocKind = "VEH_REG"
	EVP          DocKind = "EVP"
	Insurance    DocKind = "INSURANCE"
	PhotoVehicle DocKind = "PHOTO_VEHICLE"
)

// DriverKinds belong to the person; VehicleKinds to one vehicle.
var (
	DriverKinds  = []DocKind{MyKad, Licence, PSV}
	VehicleKinds = []DocKind{VehReg, EVP, Insurance, PhotoVehicle}
)

// Tracked reports whether the kind expires (and so must carry expires_on).
func (k DocKind) Tracked() bool { return k == Licence || k == PSV || k == EVP || k == Insurance }

// ForVehicle reports whether the kind belongs to a vehicle.
func (k DocKind) ForVehicle() bool {
	for _, v := range VehicleKinds {
		if v == k {
			return true
		}
	}
	return false
}

// Photo pages of a paper (DRV-BR-11).
const (
	PageFront  = "FRONT"
	PageBack   = "BACK"
	PageLeft   = "LEFT"
	PageRight  = "RIGHT"
	PageInside = "INSIDE"
)

// Pages are the photos a paper needs, one each.
func (k DocKind) Pages() []string {
	switch k {
	case MyKad:
		return []string{PageFront, PageBack}
	case PhotoVehicle:
		return []string{PageFront, PageBack, PageLeft, PageRight, PageInside}
	}
	return []string{PageFront}
}

// Photo is one uploaded photo; it belongs to a document once one is submitted with it.
type Photo struct {
	ID, DriverID, VehicleID, DocumentID string
	Kind                                DocKind
	Page, ObjectKey                     string
	Size                                int64
	SHA256                              []byte
	CreatedAt                           time.Time
}

// MaxPhotoBytes is the largest photo accepted; the app makes pictures smaller first.
const MaxPhotoBytes = 4 << 20

// Kinds are all document kinds, the driver's first.
func Kinds() []DocKind { return append(append([]DocKind{}, DriverKinds...), VehicleKinds...) }

// Known reports whether k is a document kind.
func (k DocKind) Known() bool {
	for _, v := range Kinds() {
		if v == k {
			return true
		}
	}
	return false
}

// DocState is a document's review state.
type DocState string

const (
	DocUploaded   DocState = "UPLOADED"
	DocApproved   DocState = "APPROVED"
	DocRejected   DocState = "REJECTED"
	DocExpired    DocState = "EXPIRED"
	DocSuperseded DocState = "SUPERSEDED"
)

// Document is one uploaded document.
type Document struct {
	ID, DriverID, VehicleID string
	Kind                    DocKind
	ExpiresOn               Date
	State                   DocState
	RejectReason            string
	CreatedAt               time.Time
}

// ValidOn reports whether an approved document is valid on day: it is invalid on its
// expiry date (DRV-BR-02).
func (d Document) ValidOn(day Date) bool {
	return d.State == DocApproved && (!d.Kind.Tracked() || day.Before(d.ExpiresOn))
}

// Current picks, per kind, the paper that counts on day for the driver and the given vehicle
// ("" ignores vehicle documents): an approved one that is still valid, else the newest that
// is not superseded. So a renewal that waits for review, or was sent back, does not stop the
// paper in use (DRV-BR-15).
func Current(docs []Document, vehicleID string, day Date) map[DocKind]Document {
	cur := map[DocKind]Document{}
	for _, d := range docs {
		if d.State == DocSuperseded || (d.Kind.ForVehicle() && d.VehicleID != vehicleID) {
			continue
		}
		c, ok := cur[d.Kind]
		dv, cv := d.ValidOn(day), ok && c.ValidOn(day)
		if !ok || (dv && !cv) || (dv == cv && d.CreatedAt.After(c.CreatedAt)) {
			cur[d.Kind] = d
		}
	}
	return cur
}

// Required lists the kinds a driver with vehicleID needs.
func Required(vehicleID string) []DocKind {
	if vehicleID == "" {
		return DriverKinds
	}
	return append(append([]DocKind{}, DriverKinds...), VehicleKinds...)
}

// Facts summarises a driver's documents for onboarding.
type Facts struct {
	Missing     []DocKind // required kinds with no current submitted or approved document
	AllApproved bool      // every required kind approved and valid today
	AnyRejected bool
}

// DocFacts computes Facts on day.
func DocFacts(docs []Document, vehicleID string, day Date) Facts {
	cur := Current(docs, vehicleID, day)
	f := Facts{AllApproved: vehicleID != ""}
	for _, k := range Required(vehicleID) {
		d, ok := cur[k]
		switch {
		case !ok || d.State == DocExpired:
			f.Missing = append(f.Missing, k)
			f.AllApproved = false
		case d.State == DocRejected:
			f.AnyRejected = true
			f.Missing = append(f.Missing, k)
			f.AllApproved = false
		case !d.ValidOn(day):
			f.AllApproved = false
		}
	}
	return f
}
