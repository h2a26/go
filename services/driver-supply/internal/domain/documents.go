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

// Known reports whether k is a document kind.
func (k DocKind) Known() bool {
	for _, v := range append(append([]DocKind{}, DriverKinds...), VehicleKinds...) {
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

// Current picks, per kind, the newest document that is not superseded for the driver
// and the given vehicle ("" ignores vehicle documents).
func Current(docs []Document, vehicleID string) map[DocKind]Document {
	cur := map[DocKind]Document{}
	for _, d := range docs {
		if d.State == DocSuperseded || (d.Kind.ForVehicle() && d.VehicleID != vehicleID) {
			continue
		}
		if c, ok := cur[d.Kind]; !ok || d.CreatedAt.After(c.CreatedAt) {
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
	cur := Current(docs, vehicleID)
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
