package domain

import "slices"

// Reasons a driver can be given (driver FSD §3.1, DRV-BR-12). The apps translate the code,
// so only codes on these lists are stored; staff's own words stay with staff.
const (
	ReasonOther             = "OTHER"
	ReasonVehicleTooOld     = "VEHICLE_TOO_OLD"
	ReasonVehicleNotAllowed = "VEHICLE_NOT_ALLOWED"
)

var (
	// DocumentReasons are why a paper is sent back.
	DocumentReasons = []string{"BLURRY", "INCOMPLETE", "WRONG_DOCUMENT", "MISMATCH", "EXPIRED", "SUSPECTED_FRAUD"}
	// ActionReasons are why an account is stopped or a driver is not accepted.
	ActionReasons = []string{SuspendDocumentExpired, SuspendSelfieMismatch, "MOCK_LOCATION", "SOS_PENDING_REVIEW",
		"REPORT_PENDING_REVIEW", "SAFETY_REPORT", "CANCELLATIONS", "LOW_RATING", "ACCOUNT_SHARING", "SUSPECTED_FRAUD",
		"TERMS_BROKEN", ReasonVehicleTooOld, ReasonVehicleNotAllowed, "NOT_ELIGIBLE", ReasonOther}
	// EvidenceCategories are what a decision was based on (DRV-BR-08).
	EvidenceCategories = []string{"DOCUMENT", "LIVENESS", "LOCATION_DATA", "TRIP_RECORDS", "PAYMENT_RECORDS",
		"RIDER_REPORT", EvidenceSafetyCase}
)

// EvidenceSafetyCase marks a suspension that belongs to a trust-safety case.
const EvidenceSafetyCase = "SAFETY_CASE"

// ShownReason is the reason stored for one that came from another service: a code that is
// not on the list may be an agent's own words, so it becomes OTHER.
func ShownReason(code string) string {
	if slices.Contains(ActionReasons, code) {
		return code
	}
	return ReasonOther
}

// CarReason reports whether another car solves a refusal (DRV-BR-14).
func CarReason(code string) bool {
	return code == ReasonVehicleTooOld || code == ReasonVehicleNotAllowed
}

// blockOrder is DRV-BR-17: what takes longest to solve comes first.
var blockOrder = []string{ReasonNotActive, ReasonRiskDenied, ReasonDocumentExpired, ReasonVehicleNotEligible,
	ReasonDailyHoursReached, ReasonDebtOverLimit, ReasonTrainingRequired, ReasonAttestationFailed, ReasonAttestationStale}

func longestFirst(reasons []string) []string {
	slices.SortStableFunc(reasons, func(a, b string) int {
		return slices.Index(blockOrder, a) - slices.Index(blockOrder, b)
	})
	return reasons
}
