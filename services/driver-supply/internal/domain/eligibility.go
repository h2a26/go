package domain

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"strconv"
	"time"
)

// Risk is trust-safety's CheckRisk answer for going online.
type Risk int

const (
	RiskAllow Risk = iota
	RiskDeny
	// RiskUnavailable: CheckRisk failed; fail open only for drivers with no uncleared local
	// flag and a passing attestation (TSD §6).
	RiskUnavailable
)

// Eligibility is everything the go-online decision reads (TSD §5.2).
type Eligibility struct {
	Driver      Driver
	Documents   []Document
	Vehicle     *Vehicle // the vehicle asked for; nil when it is not the driver's
	Attestation string   // access-token claim att: PASSED | FAILED | UNKNOWN
	AttestedAt  time.Time
	DebtBlocked bool // driver_debt.online_blocked (PAY-BR-09)
	Risk        Risk
	LocalFlags  bool // an uncleared risk_flags_local row for the driver or device
	OnlineToday time.Duration
	Now         time.Time
}

// Eligible returns the reasons the driver may not go online, the one that takes longest to
// solve first (DRV-BR-17); none means eligible.
// Liveness is decided separately (LivenessDue), after these pass.
func Eligible(e Eligibility, p Params) []string {
	var r []string
	switch {
	case e.Driver.Status != Active:
		r = append(r, ReasonNotActive)
	case e.Driver.TrainingDoneAt.IsZero() || e.Driver.TermsVersion != p.TermsVersion:
		r = append(r, ReasonTrainingRequired)
	}
	day := Today(e.Now)
	vehicleID := ""
	if e.Vehicle != nil {
		vehicleID = e.Vehicle.ID
	}
	cur := Current(e.Documents, vehicleID, day)
	for _, k := range Required(vehicleID) {
		if d, ok := cur[k]; !ok || !d.ValidOn(day) {
			r = append(r, ReasonDocumentExpired)
			break
		}
	}
	if e.Vehicle == nil || e.Vehicle.State != VehicleActive || len(e.Vehicle.Tiers) == 0 {
		r = append(r, ReasonVehicleNotEligible)
	}
	switch {
	case e.Attestation != "PASSED":
		r = append(r, ReasonAttestationFailed)
	case e.AttestedAt.IsZero() || e.Now.Sub(e.AttestedAt) > p.AttestationMaxAge:
		r = append(r, ReasonAttestationStale)
	}
	if e.DebtBlocked {
		r = append(r, ReasonDebtOverLimit)
	}
	if e.Risk == RiskDeny || (e.Risk == RiskUnavailable && (e.LocalFlags || e.Attestation != "PASSED")) {
		r = append(r, ReasonRiskDenied)
	}
	if p.MaxOnlineHours > 0 && e.OnlineToday >= p.MaxOnlineHours {
		r = append(r, ReasonDailyHoursReached)
	}
	return longestFirst(r)
}

// Liveness purposes.
const (
	LivenessPeriodic  = "PERIODIC"
	LivenessRandom    = "RANDOM"
	LivenessNewDevice = "NEW_DEVICE"
)

// LivenessDue says whether a selfie is needed before this session (TSD §5.5): always on
// an unconfirmed device (dev_ok=false); when the last pass is older than DRV-P-01; or by
// the random draw for the n-th session of the MYT day, which retries cannot re-roll.
func LivenessDue(d Driver, devOK bool, sessionsToday int, now time.Time, p Params, secret []byte) string {
	switch {
	case !devOK:
		return LivenessNewDevice
	case d.LastLivenessAt.IsZero() || now.Sub(d.LastLivenessAt) > p.LivenessMax:
		return LivenessPeriodic
	case RandomDraw(secret, d.ID, Today(now), sessionsToday) < p.RandomLivenessPct && !passedToday(d, now):
		return LivenessRandom
	}
	return ""
}

// passedToday: a check passed earlier the same MYT day satisfies the random draw, so a
// driver asked once is not asked again after passing.
func passedToday(d Driver, now time.Time) bool {
	return !d.LastLivenessAt.IsZero() && Today(d.LastLivenessAt) == Today(now)
}

// RandomDraw is HMAC(secret, driver ‖ MYT date ‖ n) mod 100.
func RandomDraw(secret []byte, driverID string, day Date, n int) int {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(driverID + "|" + day.String() + "|" + strconv.Itoa(n)))
	return int(binary.BigEndian.Uint64(m.Sum(nil)[:8]) % 100)
}

// LivenessOutage applies DRV-BR-10 when the vendor is down: a random check is skipped; a
// due periodic check passes once if the last pass is within 2 × DRV-P-01 (flagged for
// re-check); a new device has no fallback.
func LivenessOutage(purpose string, d Driver, now time.Time, p Params) (skip, graced bool) {
	switch purpose {
	case LivenessRandom:
		return true, false
	case LivenessPeriodic:
		ok := !d.LastLivenessAt.IsZero() && now.Sub(d.LastLivenessAt) <= 2*p.LivenessMax
		return ok, ok
	}
	return false, false
}

// SplitByDay spreads a session's online time over the MYT days it covers.
func SplitByDay(start, end time.Time) map[Date]time.Duration {
	out := map[Date]time.Duration{}
	for start.Before(end) {
		next := Today(start).AddDays(1).Time()
		if next.After(end) {
			next = end
		}
		out[Today(start)] += next.Sub(start)
		start = next
	}
	return out
}
