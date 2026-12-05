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
)

// Action is an append-only status action (DRV-BR-08: reason, evidence, appeal path).
type Action struct {
	ID, DriverID     string
	Kind             ActionKind
	Reason, Evidence string
	CaseID, Actor    string
	Resolves         string // a REACTIVATE closes the SUSPEND it names
	AppealUntil, At  time.Time
	// ParamsVersion is the parameter set version the appeal window came from (ADR-0018).
	ParamsVersion string
}

// OpenSuspensions are SUSPEND actions no REACTIVATE resolved, oldest first.
func OpenSuspensions(actions []Action) []Action {
	resolved := map[string]bool{}
	for _, a := range actions {
		if a.Kind == Reactivate {
			resolved[a.Resolves] = true
		}
	}
	var open []Action
	for _, a := range actions {
		if a.Kind == Suspend && !resolved[a.ID] {
			open = append(open, a)
		}
	}
	return open
}

// StatusAfterActions is the status implied by the actions for a driver who reached
// ACTIVE: DEACTIVATED is final; otherwise SUSPENDED while any suspension is open.
func StatusAfterActions(actions []Action) Status {
	for _, a := range actions {
		if a.Kind == Deactivate {
			return Deactivated
		}
	}
	if len(OpenSuspensions(actions)) > 0 {
		return Suspended
	}
	return Active
}

// CanSuspend reports whether a suspension may be added in status s.
func CanSuspend(s Status) bool { return s == Active || s == Suspended }
