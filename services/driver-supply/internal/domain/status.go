package domain

import "time"

// Advance applies the automatic onboarding transitions (FSD §1) until none applies.
// DOCUMENTS_PENDING → IN_REVIEW is the driver's explicit SubmitForReview, not automatic.
func Advance(d Driver, f Facts, p Params) Status {
	s := d.Status
	for {
		next := s
		switch s {
		case SignedUp:
			if d.ProfileComplete && d.DisplayName != "" && d.City != "" {
				next = DocumentsPending
			}
		case InReview:
			if f.AnyRejected {
				next = DocumentsPending
			} else if f.AllApproved {
				next = Approved
			}
		case Approved:
			if !d.TrainingDoneAt.IsZero() && d.TermsVersion == p.TermsVersion {
				next = Active
			}
		}
		if next == s {
			return s
		}
		s = next
	}
}

// ActionKind is a driver_actions row's action.
type ActionKind string

const (
	Suspend    ActionKind = "SUSPEND"
	Reactivate ActionKind = "REACTIVATE"
	Deactivate ActionKind = "DEACTIVATE"
	// Reject refuses a driver in review (DRV-BR-14).
	Reject ActionKind = "REJECT"
)

// Action is an append-only status action (DRV-BR-08: reason, evidence, appeal path).
type Action struct {
	ID, DriverID     string
	Kind             ActionKind
	Reason, Evidence string
	CaseID, Actor    string
	Resolves         string // a REACTIVATE closes the action it names
	AppealUntil, At  time.Time
	// ParamsVersion is the parameter set version the appeal window came from (ADR-0018).
	ParamsVersion string
}

// OpenSuspensions are SUSPEND actions no REACTIVATE resolved, oldest first.
func OpenSuspensions(actions []Action) []Action {
	var open []Action
	for _, a := range Standing(actions) {
		if a.Kind == Suspend {
			open = append(open, a)
		}
	}
	return open
}

// Standing are the suspensions, deactivation and refusal in force, oldest first: what the
// driver is told and may appeal against (DRV-BR-13).
func Standing(actions []Action) []Action {
	resolved := map[string]bool{}
	for _, a := range actions {
		if a.Kind == Reactivate {
			resolved[a.Resolves] = true
		}
	}
	var open []Action
	for _, a := range actions {
		if a.Kind != Reactivate && !resolved[a.ID] {
			open = append(open, a)
		}
	}
	return open
}

// StatusAfterActions is the status implied by the actions for a driver who reached
// ACTIVE: DEACTIVATED unless an appeal undid it; else SUSPENDED while any suspension is open.
func StatusAfterActions(actions []Action) Status {
	s := Active
	for _, a := range Standing(actions) {
		switch a.Kind {
		case Deactivate:
			return Deactivated
		case Suspend:
			s = Suspended
		}
	}
	return s
}

// AppealState is where a driver's appeal stands.
type AppealState string

const (
	AppealOpen    AppealState = "OPEN"
	AppealUpheld  AppealState = "UPHELD"
	AppealRefused AppealState = "REFUSED"
)

// Appeal is a driver's request to look at an action again (DRV-BR-13), one per action.
type Appeal struct {
	ID, ActionID, DriverID string
	State                  AppealState
	CreatedAt, DecidedAt   time.Time
}

// MaxAppealText is the longest appeal, in characters.
const MaxAppealText = 1000

// CanSuspend reports whether a suspension may be added in status s.
func CanSuspend(s Status) bool { return s == Active || s == Suspended }
