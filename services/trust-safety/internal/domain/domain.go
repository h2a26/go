// Package domain holds trust-safety's rules (FSD Safety and Trust, trust-safety TSD): case
// kinds and priorities, SLA targets and the parameter set.
package domain

import (
	"errors"
	"time"
)

// Case kinds (TSD §3).
const (
	KindSOS          = "SOS"
	KindRideCheck    = "RIDE_CHECK"
	KindSafetyReport = "SAFETY_REPORT"
	KindLostItem     = "LOST_ITEM"
	KindFraud        = "FRAUD"
	KindQuality      = "QUALITY_REVIEW"
	KindAppeal       = "APPEAL_REVIEW"
)

// Case states.
const (
	Open       = "OPEN"
	Acked      = "ACKED"
	InProgress = "IN_PROGRESS"
	Waiting    = "WAITING"
	Resolved   = "RESOLVED"
)

// Flag actions (RiskFlagged.action) and the flags T1 raises.
const (
	ActionSuspendDriver = "SUSPEND_DRIVER"
	FlagSOSPending      = "SOS_PENDING_REVIEW"
	FlagSafetyAction    = "SAFETY_ACTION"
	SubjectDriver       = "DRIVER"
	SubjectDevice       = "DEVICE"
)

// Roles of the staff who work cases (SAF-BR-12).
const (
	RoleAgent = "safety_agent"
	RoleLead  = "safety_lead"
)

// Reasons for refusals.
const (
	ReasonCaseNotFound   = "CASE_NOT_FOUND"
	ReasonFlagNotFound   = "FLAG_NOT_FOUND"
	ReasonTripNotFound   = "TRIP_NOT_FOUND"
	ReasonLeadOnly       = "SAFETY_LEAD_REQUIRED"
	ReasonCaseResolved   = "CASE_RESOLVED"
	ReasonSuspensionOpen = "SUSPENSION_OPEN"
	ReasonNotAssigned    = "CASE_NOT_ASSIGNED"
	ReasonLinkNotFound   = "SHARE_LINK_NOT_FOUND"
	ReasonCasePurged     = "CASE_PURGED"
	ReasonHoldNotFound   = "LEGAL_HOLD_NOT_FOUND"
	ReasonHoldLifted     = "LEGAL_HOLD_LIFTED"
)

// Target is one priority's acknowledge and resolve targets (SAF-P-06).
type Target struct {
	Ack, Resolve time.Duration
}

// Params are the SAF-P parameters (FSD Safety §4).
type Params struct {
	PinFrom, PinTo  string        // SAF-P-01, HH:MM local time (read by trip)
	ShareLinkExpiry time.Duration // SAF-P-02
	LongStop        time.Duration // SAF-P-03
	DeviationM      int           // SAF-P-04
	SOSAck          time.Duration // SAF-P-05
	// SAF-P-06 by priority P1..P4; P1's Ack is SOSAck.
	Targets           [4]Target
	EvidenceRetention time.Duration // SAF-P-07
	HoldReview        time.Duration // SAF-P-08
	ReportWindow      time.Duration // SAF-P-09
	// SAF-P-10: this many lost items not returned within LostWindow open a driver review.
	LostNotReturned int
	LostWindow      time.Duration
	Ref             string `json:"-"`
}

// DefaultParams are the FSD's values; SAF-P-06 are placeholders for Ops to confirm.
func DefaultParams() Params {
	return Params{PinFrom: "22:00", PinTo: "06:00", ShareLinkExpiry: 15 * time.Minute, LongStop: 4 * time.Minute,
		DeviationM: 1000, SOSAck: 60 * time.Second,
		Targets: [4]Target{{Resolve: 24 * time.Hour}, {Ack: 15 * time.Minute, Resolve: 24 * time.Hour},
			{Ack: 4 * time.Hour, Resolve: 72 * time.Hour}, {Ack: 24 * time.Hour, Resolve: 7 * 24 * time.Hour}},
		EvidenceRetention: 2 * 365 * 24 * time.Hour, HoldReview: 90 * 24 * time.Hour,
		ReportWindow: 30 * 24 * time.Hour, LostNotReturned: 3, LostWindow: 90 * 24 * time.Hour}
}

// Validate checks a set before it is activated.
func (p Params) Validate() error {
	switch {
	case p.SOSAck <= 0 || p.SOSAck > 5*time.Minute:
		return errors.New("SOSAck (SAF-P-05) must be between 0 and 5 minutes")
	case !clockTime(p.PinFrom) || !clockTime(p.PinTo):
		return errors.New("PinFrom and PinTo (SAF-P-01) must be times of day, HH:MM")
	case p.ShareLinkExpiry <= 0:
		return errors.New("ShareLinkExpiry (SAF-P-02) must be positive")
	case p.EvidenceRetention < 365*24*time.Hour:
		return errors.New("EvidenceRetention (SAF-P-07) must be at least a year")
	case p.HoldReview <= 0:
		return errors.New("HoldReview (SAF-P-08) must be positive")
	case p.LongStop < time.Minute || p.LongStop > 15*time.Minute:
		return errors.New("LongStop (SAF-P-03) must be between 1 and 15 minutes")
	case p.DeviationM < 200 || p.DeviationM > 10000:
		return errors.New("DeviationM (SAF-P-04) must be between 200 m and 10 km")
	case p.ReportWindow < 24*time.Hour || p.ReportWindow > 365*24*time.Hour:
		return errors.New("ReportWindow (SAF-P-09) must be between 1 and 365 days")
	case p.LostNotReturned < 1 || p.LostWindow < 24*time.Hour:
		return errors.New("LostNotReturned (SAF-P-10) needs a count of at least 1 and a window of at least a day")
	}
	for i := 1; i < 4; i++ {
		if p.Targets[i].Ack <= 0 || p.Targets[i].Resolve < p.Targets[i].Ack {
			return errors.New("each SAF-P-06 target needs an acknowledgement and a resolve time after it")
		}
	}
	if p.Targets[0].Resolve <= 0 {
		return errors.New("P1 needs a resolve target (SAF-P-06)")
	}
	return nil
}

// Due are a new case's SLA deadlines (SAF-BR-08, SAF-P-05/06).
func (p Params) Due(priority int, opened time.Time) (ack, resolve time.Time) {
	t := p.Targets[clampPriority(priority)-1]
	a := t.Ack
	if priority == 1 {
		a = p.SOSAck
	}
	return opened.Add(a), opened.Add(t.Resolve)
}

func clampPriority(p int) int {
	return min(max(p, 1), 4)
}

// LeadOnlyResolve: only a safety lead closes a P1 case (SAF-BR-12).
func LeadOnlyResolve(priority int) bool { return priority == 1 }

// Evidence phases and sources (TSD §5.7, §13.4).
const (
	PhaseOpen    = "OPEN"
	PhaseTripEnd = "TRIP_END"
	SourceTrip   = "TRIP"
	SourceTrace  = "TRACE"
)

// Ride check (SAF-FR-05, TSD §5.3, §13.6).
const (
	CheckLongStop       = "LONG_STOP"
	CheckRouteDeviation = "ROUTE_DEVIATION"
	AnswerOK            = "OK"
	AnswerNeedHelp      = "NEED_HELP"
	ReasonCheckNotFound = "RIDE_CHECK_NOT_FOUND"
	// RideCheckAnswer is the time each party has to answer (SAF-FR-05).
	RideCheckAnswer = 60 * time.Second
	// RideCheckRepeat is the least time between two prompts of one kind on a trip (§5.3).
	RideCheckRepeat = 10 * time.Minute
)

func clockTime(s string) bool { _, err := time.Parse("15:04", s); return err == nil }

// Night says whether t's clock time is in [from, to) given as HH:MM, across midnight when
// from is after to (SAF-P-01's hours, also ride check's night).
func Night(t time.Time, from, to string) bool {
	f, err1 := time.Parse("15:04", from)
	e, err2 := time.Parse("15:04", to)
	if err1 != nil || err2 != nil {
		return false
	}
	m, fm, em := t.Hour()*60+t.Minute(), f.Hour()*60+f.Minute(), e.Hour()*60+e.Minute()
	if fm <= em {
		return m >= fm && m < em
	}
	return m >= fm || m < em
}

// Reports, lost items, blocks and disclosures (SAF-BR-11/14/15, TSD §13.8).
const (
	FlagReportPending    = "REPORT_PENDING_REVIEW"
	ActionBlockPair      = "BLOCK_PAIR"
	ResolutionReturned   = "RETURNED"
	ResolutionNotReturn  = "NOT_RETURNED"
	BlockRider           = "RIDER"
	BlockSafety          = "SAFETY"
	ReasonReportTooEarly = "REPORT_TOO_EARLY"
	ReasonReportClosed   = "REPORT_WINDOW_CLOSED"
	ReasonDataReqMissing = "DATA_REQUEST_NOT_FOUND"
)

// ReportPriority is a report category's case priority (SAF-BR-14); ok false for an unknown
// category.
func ReportPriority(category string) (int, bool) {
	switch category {
	case "PHYSICAL_ASSAULT", "SEXUAL_MISCONDUCT", "IMPAIRED_DRIVING", "WRONG_DRIVER_OR_CAR":
		return 2, true
	case "DANGEROUS_DRIVING", "HARASSMENT", "DISCRIMINATION":
		return 3, true
	case "OTHER":
		return 4, true
	}
	return 0, false
}

// Fraud signals (FSD Safety §2, TSD §13.10): a FRAUD case's signal, one open case per driver,
// rider and signal.
const (
	SignalMock   = "MOCK_LOCATION"    // SAF-BR-01
	SignalSpeed  = "IMPOSSIBLE_SPEED" // SAF-BR-02
	SignalCancel = "CANCEL_TO_LOCATE" // threat model TM-10
	SignalCards  = "CARD_TESTING"     // SAF-BR-06
	// SAF-BR-05: followed by a hash of the device or the number range.
	SignalDeviceAccounts = "MULTI_ACCOUNT_DEVICE:"
	SignalRangeAccounts  = "MULTI_ACCOUNT_RANGE:"

	FlagMultiAccount = "MULTI_ACCOUNT"
	ActionBlockPromo = "BLOCK_PROMO"
	SubjectRider     = "RIDER"

	// CheckRisk contexts and their reasons (TSD §13.12).
	RiskGoOnline  = "GO_ONLINE"
	RiskAddCard   = "ADD_CARD"
	RiskRefund    = "REFUND"
	ReasonCards   = "CARD_TESTING"
	ReasonRefunds = "MANY_REFUNDS"

	FlagMockLocation = "MOCK_LOCATION"

	// SAF-BR-07's trips that count against the driver.
	TripDeviated = "ROUTE_DEVIATION"
	TripFarEnd   = "FAR_END"
)

// RiskRules are the risk rule set (TSD §13.10), a four-eyes parameter set apart from Params.
type RiskRules struct {
	// SAF-BR-01: mock pings suspend the driver pending review (otherwise the case only).
	MockSuspends bool
	// SAF-P-11: faster than SpeedMaxKmh between two points SpeedHits times within SpeedWindow.
	SpeedMaxKmh float64
	SpeedHits   int
	SpeedWindow time.Duration
	// SAF-P-12: FlaggedTrips deviated or far-ended (FarEndM from the dropoff) within FlaggedWindow.
	FlaggedTrips  int
	FlaggedWindow time.Duration
	FarEndM       float64
	// SAF-P-13: CancelPairs cancels after assignment, same rider and driver, within CancelWindow.
	CancelPairs  int
	CancelWindow time.Duration
	// SAF-P-14: card-setup attempts per rider or device within CardWindow; 3-D Secure from
	// CardStepUp, refused from CardDeny.
	CardStepUp, CardDeny int
	CardWindow           time.Duration
	// SAF-P-15: a rider's refund requests within RefundWindow before no automatic refund.
	RefundStepUp int
	RefundWindow time.Duration
	// SAF-P-16: new rider accounts per device within DeviceWindow, per number range within
	// RangeWindow, from which the new rider's promos are blocked.
	DeviceAccounts, RangeAccounts int
	DeviceWindow, RangeWindow     time.Duration
	Ref                           string `json:"-"`
}

// DefaultRiskRules are the owner's placeholders of 2026-12-17, for the T&S team to confirm.
func DefaultRiskRules() RiskRules {
	return RiskRules{MockSuspends: true, SpeedMaxKmh: 200, SpeedHits: 2, SpeedWindow: 10 * time.Minute,
		FlaggedTrips: 5, FlaggedWindow: 30 * 24 * time.Hour, FarEndM: 1000, CancelPairs: 3, CancelWindow: 7 * 24 * time.Hour,
		CardStepUp: 3, CardDeny: 6, CardWindow: 24 * time.Hour, RefundStepUp: 3, RefundWindow: 30 * 24 * time.Hour,
		DeviceAccounts: 3, RangeAccounts: 20, DeviceWindow: 30 * 24 * time.Hour, RangeWindow: 24 * time.Hour}
}

// SignalRetention is how long trip signals and cancels are kept for counting (TSD §13.10).
const SignalRetention = 90 * 24 * time.Hour

// Validate checks a rule set before it is activated; every window fits in SignalRetention.
func (r RiskRules) Validate() error {
	switch {
	case r.SpeedMaxKmh < 120 || r.SpeedMaxKmh > 1000:
		return errors.New("SpeedMaxKmh (SAF-P-11) must be between 120 and 1000")
	case r.SpeedHits < 1 || r.SpeedWindow < time.Minute || r.SpeedWindow > time.Hour:
		return errors.New("SpeedHits must be at least 1 and SpeedWindow (SAF-P-11) between 1 minute and 1 hour")
	case r.FlaggedTrips < 2 || r.FlaggedWindow < 24*time.Hour || r.FlaggedWindow > SignalRetention:
		return errors.New("FlaggedTrips must be at least 2 and FlaggedWindow (SAF-P-12) between 1 and 90 days")
	case r.FarEndM < 200 || r.FarEndM > 10000:
		return errors.New("FarEndM (SAF-P-12) must be between 200 and 10000 m")
	case r.CancelPairs < 2 || r.CancelWindow < 24*time.Hour || r.CancelWindow > SignalRetention:
		return errors.New("CancelPairs must be at least 2 and CancelWindow (SAF-P-13) between 1 and 90 days")
	case r.CardStepUp < 2 || r.CardDeny <= r.CardStepUp || r.CardWindow < time.Hour || r.CardWindow > 30*24*time.Hour:
		return errors.New("CardStepUp at least 2, CardDeny above it and CardWindow (SAF-P-14) between 1 hour and 30 days")
	case r.RefundStepUp < 2 || r.RefundWindow < 24*time.Hour || r.RefundWindow > SignalRetention:
		return errors.New("RefundStepUp at least 2 and RefundWindow (SAF-P-15) between 1 and 90 days")
	case r.DeviceAccounts < 2 || r.RangeAccounts < 2 || r.DeviceWindow < 24*time.Hour || r.DeviceWindow > SignalRetention ||
		r.RangeWindow < time.Hour || r.RangeWindow > SignalRetention:
		return errors.New("DeviceAccounts and RangeAccounts at least 2, their windows (SAF-P-16) within 90 days")
	}
	return nil
}
