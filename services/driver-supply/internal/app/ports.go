// Package app holds driver-supply's use cases (driver-supply TSD §5): onboarding, going
// online and offline, liveness, status actions, and the sweeper and expiry jobs.
// PostgreSQL is the record (Store); the driver's live state is drv:{id} in valkey-geo
// (DriverState), written only after the record commits.
package app

import (
	"context"
	"errors"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/h2a26/go/internal/driverstate"
	"github.com/h2a26/go/services/driver-supply/internal/domain"
)

// Session is an online session.
type Session struct {
	ID, DriverID, VehicleID, DeviceID string
	TierMask                          uint32
	CashOK, PendingOffline            bool
	StartedAt, EndedAt                time.Time
	EndReason                         string
	// ParamsVersion is the parameter set version (driver-supply@/v3) that decided the
	// session's eligibility and liveness (ADR-0018).
	ParamsVersion string
}

// Liveness is one selfie check.
type Liveness struct {
	ID, DriverID, DeviceID, Purpose, VendorRef string
	Result                                     string // PENDING | PASSED | FAILED
	At                                         time.Time
}

// Debt is the local copy of payments' DriverDebtStatusChanged (PAY-BR-09).
type Debt struct{ CashAllowed, OnlineBlocked bool }

// Store opens transactions and serves reads outside one.
type Store interface {
	Tx(ctx context.Context, fn func(Tx) error) error
	// OpenSessions lists every open session (the sweeper's input).
	OpenSessions(ctx context.Context) ([]Session, error)
	ReviewQueue(ctx context.Context, limit int) ([]domain.Document, error)
	// DocumentsExpiringOn lists approved tracked documents expiring on day.
	DocumentsExpiringOn(ctx context.Context, day domain.Date) ([]domain.Document, error)
	// DocumentsExpiredBy lists approved tracked documents with expires_on ≤ day.
	DocumentsExpiredBy(ctx context.Context, day domain.Date) ([]domain.Document, error)

	// UnusedPhotosBefore lists photos without a document created before t.
	UnusedPhotosBefore(ctx context.Context, t time.Time, limit int) ([]domain.Photo, error)
	// DeletePhoto removes a photo's row, unless a document uses it.
	DeletePhoto(ctx context.Context, id string) error
	// OpenAppeals lists open appeals with their action, oldest first.
	OpenAppeals(ctx context.Context, limit int) ([]AppealRow, error)

	// SearchVehicleModels finds active catalog models by make and model (SVC-FR-04).
	SearchVehicleModels(ctx context.Context, q string, limit int) ([]domain.VehicleModel, error)
	// ActiveDriversAfter pages ACTIVE driver IDs in ID order (the weekly run).
	ActiveDriversAfter(ctx context.Context, after string, limit int) ([]string, error)
	// StartRun records the weekly run for due; false when it already started.
	StartRun(ctx context.Context, due, now time.Time) (bool, error)
	FinishRun(ctx context.Context, due, now time.Time, drivers, changed int) error
	// SetQuality stores a driver's quality figures (SVC-BR-03).
	SetQuality(ctx context.Context, driverID string, q domain.Quality, now time.Time) error
}

// Tx is the work one use case does atomically.
type Tx interface {
	// Driver reads a driver; lock takes the row lock that serialises status changes and
	// session starts (TSD §5.3).
	Driver(ctx context.Context, id string, lock bool) (domain.Driver, error)
	// CreateDriver inserts a SIGNED_UP driver; false when it exists.
	CreateDriver(ctx context.Context, id string, now time.Time) (bool, error)
	UpdateDriver(ctx context.Context, d domain.Driver, now time.Time) error
	// SetIdentity stores the sealed legal name and IC; IC_ALREADY_REGISTERED when another
	// driver that is not deactivated holds the IC.
	SetIdentity(ctx context.Context, driverID string, nameEnc, icEnc, icBidx []byte) error
	// LegalName is the sealed legal name; nil before the profile has one.
	LegalName(ctx context.Context, driverID string) ([]byte, error)

	Vehicles(ctx context.Context, driverID string) ([]domain.Vehicle, error)
	// PlateActive reports whether the plate is in use on another driver's account.
	PlateActive(ctx context.Context, plate, exceptDriver string) (bool, error)
	InsertVehicle(ctx context.Context, v domain.Vehicle) error
	// SetVehicleState fails with PLATE_TAKEN when activating a plate active elsewhere.
	SetVehicleState(ctx context.Context, id string, s domain.VehicleState) error
	SetVehicleTiers(ctx context.Context, id string, tiers []string, rulesVersion string) error
	// VehicleModel reads an active catalog model; false when there is none.
	VehicleModel(ctx context.Context, id string) (domain.VehicleModel, bool, error)

	Quality(ctx context.Context, driverID string) (domain.Quality, error)
	ServiceTypes(ctx context.Context, driverID string) ([]domain.Held, error)
	// PutServiceTypes stores a driver's rows; true when any held value changed.
	PutServiceTypes(ctx context.Context, driverID string, rows []domain.Held, now time.Time) (bool, error)
	// SetSwitchedOff records the driver's choice; false when the driver has no such row.
	SetSwitchedOff(ctx context.Context, driverID, tier string, off bool) (bool, error)
	SetSessionTierMask(ctx context.Context, sessionID string, mask uint32) error

	Documents(ctx context.Context, driverID string) ([]domain.Document, error)
	Document(ctx context.Context, id string) (domain.Document, error)
	InsertDocument(ctx context.Context, d domain.Document, numberEnc []byte) error
	// SupersedeWaiting marks earlier copies of the same paper that wait for review or were
	// sent back SUPERSEDED; an approved one stays in use (DRV-BR-15).
	SupersedeWaiting(ctx context.Context, d domain.Document) error
	InsertPhoto(ctx context.Context, p domain.Photo) error
	// UnusedPhotos reads the driver's photos among ids that no document uses.
	UnusedPhotos(ctx context.Context, driverID string, ids []string) ([]domain.Photo, error)
	// UsePhotos gives unused photos to a document; false when one was used meanwhile.
	UsePhotos(ctx context.Context, documentID, driverID string, ids []string) (bool, error)
	DocumentPhotos(ctx context.Context, documentID string) ([]domain.Photo, error)
	SetDocumentState(ctx context.Context, id string, s domain.DocState, reason, reviewer string) error
	// SupersedeOthers marks every other document of the same driver, kind and vehicle SUPERSEDED.
	SupersedeOthers(ctx context.Context, d domain.Document) error
	// RemindOnce records a reminder; false when it was already sent.
	RemindOnce(ctx context.Context, documentID string, days int) (bool, error)

	Actions(ctx context.Context, driverID string) ([]domain.Action, error)
	InsertAction(ctx context.Context, a domain.Action) error
	// Appeals are the driver's appeals by action ID.
	Appeals(ctx context.Context, driverID string) (map[string]domain.Appeal, error)
	Appeal(ctx context.Context, id string) (domain.Appeal, error)
	// InsertAppeal fails with APPEAL_EXISTS when the action has one.
	InsertAppeal(ctx context.Context, a domain.Appeal, textEnc []byte) error
	// CloseAppeal decides the action's open appeal; without one it does nothing.
	CloseAppeal(ctx context.Context, actionID string, s domain.AppealState, actor, note string, now time.Time) error

	OpenSession(ctx context.Context, driverID string) (Session, bool, error)
	// InsertSession opens s; when the driver already has an open session, it returns that
	// one and false.
	InsertSession(ctx context.Context, s Session) (Session, bool, error)
	// EndSession closes an open session and adds its time to online_hours_daily; false
	// when it was already closed.
	EndSession(ctx context.Context, id, reason string, now time.Time) (bool, error)
	SetPendingOffline(ctx context.Context, sessionID string, pending bool) error
	SessionsStartedOn(ctx context.Context, driverID string, day domain.Date) (int, error)
	OnlineOn(ctx context.Context, driverID string, day domain.Date, now time.Time) (time.Duration, error)

	Debt(ctx context.Context, driverID string) (Debt, error)
	// SetDebt applies payments' DriverDebtStatusChanged; an update older than the stored
	// one is ignored.
	SetDebt(ctx context.Context, driverID string, d Debt, at time.Time) error
	// LocalRiskFlags reports an uncleared flag on the driver or the device (TSD §6).
	LocalRiskFlags(ctx context.Context, driverID, deviceID string) (bool, error)
	// PutRiskFlag keeps trust-safety's flag (cleared is final) and reports whether it
	// changed; ActionID is the suspension the flag caused, if any.
	PutRiskFlag(ctx context.Context, f RiskFlag) (changed bool, actionID string, err error)
	SetRiskFlagAction(ctx context.Context, flagID, actionID string) error

	InsertLiveness(ctx context.Context, l Liveness) error
	Liveness(ctx context.Context, id string) (Liveness, error)
	SetLivenessResult(ctx context.Context, id, result string, score float64, now time.Time) error

	Publish(ctx context.Context, events ...Event) error
}

// AppealRow is an open appeal as stored; the text is sealed.
type AppealRow struct {
	Appeal  domain.Appeal
	Action  domain.Action
	TextEnc []byte
}

// Event is one outbox message, keyed by driver: an OutboundMessage goes to the driver's phone on
// device.outbound.v1, everything else to supply.driver.status.v1.
type Event struct {
	DriverID string
	Payload  proto.Message
}

// DriverState is drv:{id} in valkey-geo (internal/driverstate).
type DriverState interface {
	CAS(ctx context.Context, driverID string, c driverstate.CAS) (driverstate.Result, error)
	SetAttrs(ctx context.Context, driverID string, a driverstate.Attrs) (bool, error)
	Get(ctx context.Context, driverID string) (driverstate.Snapshot, error)
	GetMany(ctx context.Context, driverIDs []string) ([]driverstate.Snapshot, error)
}

// RiskFlag is trust-safety's RiskFlagged for a driver or a device.
type RiskFlag struct {
	ID, CaseID, SubjectType, SubjectID, Flag, Action, Reason string
	Cleared                                                  bool
	At                                                       time.Time
}

// Risk is trust-safety's CheckRisk; an error means unavailable (TSD §6).
type Risk interface {
	CheckGoOnline(ctx context.Context, driverID, deviceID string) (allow bool, err error)
}

// ErrVendorDown is the liveness vendor being unreachable (DRV-BR-10).
var ErrVendorDown = errors.New("liveness vendor unavailable")

// LivenessVendor is the selfie-liveness vendor; results are fetched server-side, never
// taken from the app (TSD §5.5).
type LivenessVendor interface {
	Start(ctx context.Context, driverID, purpose string) (vendorRef, sdkToken string, err error)
	Result(ctx context.Context, vendorRef string) (passed, faceMismatch bool, score float64, err error)
	Up(ctx context.Context) bool
}

// Identity is the identity service.
type Identity interface {
	ConfirmDevice(ctx context.Context, driverID, deviceID string) error
}

// Crypto is field encryption and blind indexes (internal/fieldcrypt).
type Crypto interface {
	Seal(plain []byte, aad string) ([]byte, error)
	Open(sealed []byte, aad string) ([]byte, error)
	Index(purpose string, parts ...string) []byte
}
