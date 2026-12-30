// Package domain holds driver-supply's rules (driver-supply TSD §5, driver FSD): the
// onboarding and status state machine, document validity, vehicle tiers, the
// online-eligibility decision, liveness scheduling and suspensions. No I/O.
package domain

import (
	"errors"
	"strings"
	"time"
)

// Status is a driver's account status (FSD §1).
type Status string

const (
	SignedUp         Status = "SIGNED_UP"
	DocumentsPending Status = "DOCUMENTS_PENDING"
	InReview         Status = "IN_REVIEW"
	Approved         Status = "APPROVED"
	Active           Status = "ACTIVE"
	Suspended        Status = "SUSPENDED"
	Rejected         Status = "REJECTED"
	Deactivated      Status = "DEACTIVATED"
)

// Refusal and error reasons (ErrorInfo.reason, TSD §2).
const (
	ReasonNotActive          = "NOT_ACTIVE"
	ReasonDocumentExpired    = "DOCUMENT_EXPIRED"
	ReasonVehicleNotEligible = "VEHICLE_NOT_ELIGIBLE"
	ReasonAttestationFailed  = "ATTESTATION_FAILED"
	ReasonAttestationStale   = "ATTESTATION_STALE"
	ReasonDebtOverLimit      = "DEBT_OVER_LIMIT"
	ReasonLivenessRequired   = "LIVENESS_REQUIRED"
	ReasonLivenessFailed     = "LIVENESS_FAILED"
	ReasonDailyHoursReached  = "DAILY_HOURS_REACHED"
	ReasonRiskDenied         = "RISK_DENIED"
	ReasonTrainingRequired   = "TRAINING_REQUIRED"

	ReasonDriverNotFound      = "DRIVER_NOT_FOUND"
	ReasonVehicleNotFound     = "VEHICLE_NOT_FOUND"
	ReasonDocumentNotFound    = "DOCUMENT_NOT_FOUND"
	ReasonDocumentsIncomplete = "DOCUMENTS_INCOMPLETE"
	ReasonIllegalStatus       = "ILLEGAL_STATUS"
	ReasonPlateTaken          = "PLATE_TAKEN"
	ReasonICTaken             = "IC_ALREADY_REGISTERED"
	ReasonLegalNameMissing    = "LEGAL_NAME_MISSING"
	ReasonActionNotFound      = "ACTION_NOT_FOUND"
	ReasonLivenessNotFound    = "LIVENESS_NOT_FOUND"

	ReasonPhotosIncomplete = "PHOTOS_INCOMPLETE"
	ReasonUploadNotFound   = "UPLOAD_NOT_FOUND"
	ReasonUploadMismatch   = "UPLOAD_MISMATCH"
	ReasonQuizNotPassed    = "QUIZ_NOT_PASSED"
	ReasonTrainingOutdated = "TRAINING_OUTDATED"
	ReasonTermsOutdated    = "TERMS_OUTDATED"
	ReasonAppealExists     = "APPEAL_EXISTS"
	ReasonAppealClosed     = "APPEAL_CLOSED"
	ReasonAppealNotFound   = "APPEAL_NOT_FOUND"
	ReasonAppealOwnAction  = "APPEAL_OWN_ACTION"
	ReasonSafetyCaseOpen   = "SAFETY_CASE_OPEN"
	ReasonUnknownReason    = "UNKNOWN_REASON"
)

// Suspension reason codes the service itself uses.
const (
	SuspendDocumentExpired = "DOCUMENT_EXPIRED"
	SuspendSelfieMismatch  = "SELFIE_MISMATCH"
)

// Offline reasons (DriverWentOffline.reason).
const (
	OfflineDriver      = "DRIVER"
	OfflineNoSignal    = "NO_SIGNAL"
	OfflinePending     = "PENDING_OFFLINE"
	OfflineReconciled  = "RECONCILED"
	OfflineSuspended   = "SUSPENDED"
	OfflineDeactivated = "DEACTIVATED"
	OfflineRaced       = "STATUS_CHANGED"
	OfflineDocument    = "DOCUMENT_EXPIRED"
	OfflineMissed      = "CONSECUTIVE_TIMEOUTS" // dispatch, DSP-BR-05
	OfflineHours       = "HOURS_REACHED"        // DRV-BR-09
)

// ShiftEndReason is what the driver's app is told about an offline reason (DRV-BR-19): ""
// when the driver asked for it, and never more than ACCOUNT_STOPPED for a stopped account.
func ShiftEndReason(offline string) string {
	switch offline {
	case OfflineDriver, OfflinePending:
		return ""
	case OfflineMissed:
		return "MISSED_OFFERS"
	case OfflineNoSignal, OfflineHours:
		return offline
	case OfflineDocument:
		return "PAPER_RAN_OUT"
	case OfflineSuspended, OfflineDeactivated:
		return "ACCOUNT_STOPPED"
	}
	return "OTHER"
}

// Params are DRV-P-* and the eligibility limits (FSD §4; internal/params later).
type Params struct {
	LivenessMax       time.Duration // DRV-P-01
	RandomLivenessPct int           // DRV-P-02
	AppealWindow      time.Duration // DRV-P-09
	MaxOnlineHours    time.Duration // DRV-P-10; 0 = no limit
	LivenessGrace     time.Duration // DRV-P-11
	UnusedPhotoMax    time.Duration // DRV-P-12
	AttestationMaxAge time.Duration
	NoSignal          time.Duration
	TermsVersion      string
	ExpiryReminders   []int // days before expiry
	// Ref is the active version's reference (driver-supply@/v3), filled in by the
	// parameter store and never stored in the set's body.
	Ref string `json:"-"`
}

// DefaultParams are the FSD's illustrative defaults.
func DefaultParams() Params {
	return Params{LivenessMax: 7 * 24 * time.Hour, RandomLivenessPct: 10, AppealWindow: 14 * 24 * time.Hour,
		LivenessGrace: 24 * time.Hour, UnusedPhotoMax: 24 * time.Hour, AttestationMaxAge: 24 * time.Hour, NoSignal: 5 * time.Minute,
		TermsVersion: "2026-11", ExpiryReminders: []int{30, 7, 1}}
}

// MYT is Malaysia time (UTC+8, no daylight saving): days, expiry and hours are counted in it.
var MYT = time.FixedZone("MYT", 8*3600)

// Date is a calendar day.
type Date struct {
	Y int
	M time.Month
	D int
}

// Today is the MYT date of t.
func Today(t time.Time) Date {
	y, m, d := t.In(MYT).Date()
	return Date{y, m, d}
}

// ParseDate reads YYYY-MM-DD.
func ParseDate(s string) (Date, bool) {
	t, err := time.Parse(time.DateOnly, s)
	if err != nil {
		return Date{}, false
	}
	return Date{t.Year(), t.Month(), t.Day()}, true
}

func (d Date) String() string { return d.Time().Format(time.DateOnly) }

// Time is midnight MYT starting d.
func (d Date) Time() time.Time { return time.Date(d.Y, d.M, d.D, 0, 0, 0, 0, MYT) }

// IsZero reports an unset date.
func (d Date) IsZero() bool { return d == Date{} }

// Before compares dates.
func (d Date) Before(o Date) bool { return d.Time().Before(o.Time()) }

// AddDays shifts d.
func (d Date) AddDays(n int) Date { return Today(d.Time().AddDate(0, 0, n)) }

// Driver is the profile and status.
type Driver struct {
	ID, City, DisplayName string
	Status                Status
	ProfileComplete       bool // legal name and IC recorded
	AcceptCash            bool
	ActiveVehicleID       string
	TrainingDoneAt        time.Time
	TrainingVersion       string
	TermsVersion          string
	LastLivenessAt        time.Time
	ActivatedAt           time.Time // first time ACTIVE
}

// NormalizePlate uppercases and strips spaces and hyphens ("wxy 1234" → "WXY1234").
func NormalizePlate(p string) (string, bool) {
	var b strings.Builder
	for _, r := range strings.ToUpper(p) {
		switch {
		case r == ' ' || r == '-':
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			return "", false
		}
	}
	n := b.String()
	return n, len(n) >= 2 && len(n) <= 10
}

// Validate refuses a set that would break onboarding or going online (ADR-0018).
func (p Params) Validate() error {
	switch {
	case p.TermsVersion == "":
		return errors.New("TermsVersion is required")
	case p.RandomLivenessPct > 100:
		return errors.New("RandomLivenessPct is a percentage")
	case p.LivenessMax <= 0 || p.NoSignal <= 0 || p.AttestationMaxAge <= 0:
		return errors.New("LivenessMax, NoSignal and AttestationMaxAge must be positive")
	case p.UnusedPhotoMax < time.Hour:
		return errors.New("UnusedPhotoMax must be at least an hour, so a driver can finish a paper")
	}
	return nil
}
