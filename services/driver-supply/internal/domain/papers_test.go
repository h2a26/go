package domain

import (
	"slices"
	"testing"
	"time"
)

// DRV-BR-15: the paper in use counts until its last day, whatever happens to its renewal.
func TestRenewingEarly(t *testing.T) {
	now := time.Date(2026, 12, 30, 3, 0, 0, 0, time.UTC)
	docs := fullDocs("v", date("2027-01-06"), now)
	renewal := Document{ID: "new", Kind: PSV, State: DocUploaded, ExpiresOn: date("2028-01-06"), CreatedAt: now.Add(time.Hour)}
	for _, state := range []DocState{DocUploaded, DocRejected} {
		renewal.State = state
		all := append(slices.Clone(docs), renewal)
		if got := Current(all, "v", Today(now))[PSV]; got.ID != string(PSV) {
			t.Errorf("renewal %s: %s counts", state, got.ID)
		}
		if !DocFacts(all, "v", Today(now)).AllApproved {
			t.Errorf("renewal %s stops the driver", state)
		}
		// On its last day the old paper is over, and the renewal is what the driver is told about.
		if got := Current(all, "v", date("2027-01-06"))[PSV]; got.ID != "new" {
			t.Errorf("after the last day: %s counts", got.ID)
		}
	}
	renewal.State = DocApproved
	if got := Current(append(docs, renewal), "v", Today(now))[PSV]; got.ID != "new" {
		t.Errorf("an approved renewal does not count: %s", got.ID)
	}
}

func TestEveryKindHasPages(t *testing.T) {
	for _, k := range Kinds() {
		if p := k.Pages(); len(p) == 0 || len(p) > 5 || !slices.Contains(p, PageFront) {
			t.Errorf("%s: %v", k, p)
		}
	}
	if len(MyKad.Pages()) != 2 || len(PhotoVehicle.Pages()) != 5 {
		t.Error("the MyKad has two sides, and a car five photos")
	}
}

// An agent's own words never reach the driver (DRV-BR-12).
func TestShownReason(t *testing.T) {
	if ShownReason("SOS_PENDING_REVIEW") != "SOS_PENDING_REVIEW" || ShownReason("driver shouted at the rider") != ReasonOther {
		t.Fatal("reasons from trust-safety")
	}
}

// DRV-BR-17: every reason has a place in the order, and the longest comes first.
func TestLongestFirst(t *testing.T) {
	got := longestFirst([]string{ReasonAttestationStale, ReasonDailyHoursReached, ReasonDocumentExpired, ReasonDebtOverLimit})
	want := []string{ReasonDocumentExpired, ReasonDailyHoursReached, ReasonDebtOverLimit, ReasonAttestationStale}
	if !slices.Equal(got, want) {
		t.Fatalf("%v", got)
	}
}

func TestUndoneActionsDoNotStand(t *testing.T) {
	acts := []Action{{ID: "s", Kind: Suspend}, {ID: "d", Kind: Deactivate}, {ID: "u", Kind: Reactivate, Resolves: "d"}}
	if s := StatusAfterActions(acts); s != Suspended {
		t.Fatalf("a deactivation undone while a suspension is open: %s", s)
	}
	if s := StatusAfterActions(append(acts, Action{ID: "u2", Kind: Reactivate, Resolves: "s"})); s != Active {
		t.Fatalf("all undone: %s", s)
	}
}
