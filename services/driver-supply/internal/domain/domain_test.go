package domain

import (
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"
)

var p = DefaultParams()

func date(s string) Date { d, _ := ParseDate(s); return d }

// A document is refused on its expiry date and accepted the day before, in MYT (TSD §11).
func TestExpiryBoundaryMYT(t *testing.T) {
	doc := Document{Kind: PSV, State: DocApproved, ExpiresOn: date("2026-12-05")}
	lastMinute := time.Date(2026, 12, 4, 15, 59, 0, 0, time.UTC) // 23:59 MYT on the 4th
	midnight := time.Date(2026, 12, 4, 16, 0, 0, 0, time.UTC)    // 00:00 MYT on the 5th
	if !doc.ValidOn(Today(lastMinute)) {
		t.Fatal("refused the day before expiry")
	}
	if doc.ValidOn(Today(midnight)) {
		t.Fatal("accepted on the expiry date")
	}
	if !(Document{Kind: MyKad, State: DocApproved}).ValidOn(Today(midnight)) {
		t.Fatal("untracked document must not expire")
	}
}

func fullDocs(vehicleID string, expires Date, at time.Time) []Document {
	var ds []Document
	for _, k := range Required(vehicleID) {
		d := Document{ID: string(k), Kind: k, State: DocApproved, CreatedAt: at}
		if k.ForVehicle() {
			d.VehicleID = vehicleID
		}
		if k.Tracked() {
			d.ExpiresOn = expires
		}
		ds = append(ds, d)
	}
	return ds
}

func TestOnboardingPath(t *testing.T) {
	now := time.Date(2026, 12, 4, 3, 0, 0, 0, time.UTC)
	d := Driver{ID: "d", Status: SignedUp}
	if Advance(d, Facts{}, p) != SignedUp {
		t.Fatal("advanced without a profile")
	}
	d.DisplayName, d.City, d.ProfileComplete = "Aminah", "KUL", true
	if d.Status = Advance(d, Facts{}, p); d.Status != DocumentsPending {
		t.Fatalf("after profile: %s", d.Status)
	}
	docs := fullDocs("v", date("2027-06-01"), now)
	docs[1].State = DocUploaded
	f := DocFacts(docs, "v", Today(now))
	if len(f.Missing) != 0 || f.AllApproved {
		t.Fatalf("facts with one uploaded: %+v", f)
	}
	d.Status = InReview
	docs[1].State = DocRejected
	if s := Advance(d, DocFacts(docs, "v", Today(now)), p); s != DocumentsPending {
		t.Fatalf("after a rejection: %s", s)
	}
	docs[1].State = DocApproved
	if d.Status = Advance(d, DocFacts(docs, "v", Today(now)), p); d.Status != Approved {
		t.Fatalf("all approved: %s", d.Status)
	}
	d.TrainingDoneAt, d.TermsVersion = now, "old"
	if Advance(d, Facts{}, p) != Approved {
		t.Fatal("active with old terms")
	}
	d.TermsVersion = p.TermsVersion
	if Advance(d, Facts{}, p) != Active {
		t.Fatal("not active with training and terms")
	}
	// No vehicle: vehicle documents are not required, but nothing is ever all-approved.
	if f := DocFacts(fullDocs("", date("2027-01-01"), now), "", Today(now)); f.AllApproved || len(f.Missing) != 0 {
		t.Fatalf("without a vehicle: %+v", f)
	}
}

func TestSuspensionsResolve(t *testing.T) {
	acts := []Action{{ID: "s1", Kind: Suspend, Reason: SuspendDocumentExpired}, {ID: "s2", Kind: Suspend, Reason: "FRAUD"}}
	if StatusAfterActions(acts) != Suspended || len(OpenSuspensions(acts)) != 2 {
		t.Fatal("two open suspensions")
	}
	acts = append(acts, Action{ID: "r1", Kind: Reactivate, Resolves: "s1"})
	if StatusAfterActions(acts) != Suspended {
		t.Fatal("one suspension still open")
	}
	acts = append(acts, Action{ID: "r2", Kind: Reactivate, Resolves: "s2"})
	if StatusAfterActions(acts) != Active {
		t.Fatal("all resolved must be active")
	}
	if StatusAfterActions(append(acts, Action{ID: "d1", Kind: Deactivate})) != Deactivated {
		t.Fatal("deactivation is final")
	}
}

func TestPlates(t *testing.T) {
	if n, ok := NormalizePlate("wxy-1234 "); !ok || n != "WXY1234" {
		t.Fatalf("plate: %q %v", n, ok)
	}
	if _, ok := NormalizePlate("WX*1"); ok {
		t.Fatal("accepted a bad plate")
	}
}

func eligible(now time.Time) Eligibility {
	v := &Vehicle{ID: "v", State: VehicleActive, Tiers: []string{"car"}}
	return Eligibility{
		Driver:    Driver{ID: "d", Status: Active, TrainingDoneAt: now, TermsVersion: p.TermsVersion, LastLivenessAt: now},
		Documents: fullDocs("v", Today(now).AddDays(30), now.Add(-time.Hour)),
		Vehicle:   v, Attestation: "PASSED", AttestedAt: now.Add(-time.Hour), Now: now,
	}
}

// Any single failing input makes the driver ineligible with that input's reason (TSD §11).
func TestEligibilityEveryFailureHasAReason(t *testing.T) {
	now := time.Date(2026, 12, 4, 3, 0, 0, 0, time.UTC)
	if r := Eligible(eligible(now), p); len(r) != 0 {
		t.Fatalf("baseline refused: %v", r)
	}
	pp := p
	pp.MaxOnlineHours = 10 * time.Hour
	breaks := []struct {
		reason string
		mut    func(*Eligibility)
	}{
		{ReasonNotActive, func(e *Eligibility) { e.Driver.Status = Suspended }},
		{ReasonTrainingRequired, func(e *Eligibility) { e.Driver.TermsVersion = "old" }},
		{ReasonDocumentExpired, func(e *Eligibility) { e.Documents[1].ExpiresOn = Today(now) }},
		{ReasonDocumentExpired, func(e *Eligibility) { e.Documents = e.Documents[1:] }},
		{ReasonVehicleNotEligible, func(e *Eligibility) {
			if e.Vehicle != nil {
				e.Vehicle.State = VehiclePending
			}
		}},
		{ReasonVehicleNotEligible, func(e *Eligibility) {
			if e.Vehicle != nil {
				e.Vehicle.Tiers = nil
			}
		}},
		{ReasonVehicleNotEligible, func(e *Eligibility) { e.Vehicle = nil }},
		{ReasonAttestationFailed, func(e *Eligibility) { e.Attestation = "FAILED" }},
		{ReasonAttestationStale, func(e *Eligibility) { e.AttestedAt = now.Add(-25 * time.Hour) }},
		{ReasonDebtOverLimit, func(e *Eligibility) { e.DebtBlocked = true }},
		{ReasonRiskDenied, func(e *Eligibility) { e.Risk = RiskDeny }},
		{ReasonRiskDenied, func(e *Eligibility) { e.Risk, e.LocalFlags = RiskUnavailable, true }},
		{ReasonDailyHoursReached, func(e *Eligibility) { e.OnlineToday = 10 * time.Hour }},
	}
	rapid.Check(t, func(t *rapid.T) {
		e := eligible(now)
		picked := rapid.SliceOfDistinct(rapid.IntRange(0, len(breaks)-1), rapid.ID).Draw(t, "breaks")
		for _, i := range picked {
			breaks[i].mut(&e)
		}
		got := Eligible(e, pp)
		if len(picked) > 0 && len(got) == 0 {
			t.Fatalf("eligible despite %v", picked)
		}
		if len(picked) == 0 && len(got) != 0 {
			t.Fatalf("refused with no failure: %v", got)
		}
		if len(picked) == 1 && !slices.Contains(got, breaks[picked[0]].reason) {
			t.Fatalf("break %d gave %v, want %s", picked[0], got, breaks[picked[0]].reason)
		}
	})
	// CheckRisk down: open for a clean driver with a passing attestation.
	e := eligible(now)
	e.Risk = RiskUnavailable
	if r := Eligible(e, p); len(r) != 0 {
		t.Fatalf("fail-open refused: %v", r)
	}
}

func TestLivenessDue(t *testing.T) {
	now := time.Date(2026, 12, 4, 3, 0, 0, 0, time.UTC)
	secret := []byte("s")
	d := Driver{ID: "d", LastLivenessAt: now.Add(-24 * time.Hour)}
	if LivenessDue(d, false, 0, now, p, secret) != LivenessNewDevice {
		t.Fatal("new device must need liveness")
	}
	if LivenessDue(Driver{ID: "d"}, true, 0, now, p, secret) != LivenessPeriodic {
		t.Fatal("never checked must be periodic")
	}
	// The draw for the n-th session is fixed: retries get the same answer.
	hits := 0
	for i := range 2000 {
		d := Driver{ID: string(rune('a'+i%26)) + string(rune(i)), LastLivenessAt: now.Add(-48 * time.Hour)}
		first := LivenessDue(d, true, 0, now, p, secret)
		for range 3 {
			if LivenessDue(d, true, 0, now, p, secret) != first {
				t.Fatal("retry re-rolled the draw")
			}
		}
		if first == LivenessRandom {
			hits++
		}
	}
	if hits < 120 || hits > 290 { // 10% of 2000 = 200
		t.Fatalf("random checks %d of 2000, want about 200", hits)
	}
	// Passing today satisfies the draw.
	d = Driver{ID: "d", LastLivenessAt: now.Add(-time.Minute)}
	if LivenessDue(d, true, 0, now, Params{LivenessMax: p.LivenessMax, RandomLivenessPct: 100}, secret) != "" {
		t.Fatal("asked again after passing today")
	}
	// Vendor down: random skipped, periodic graced once within 2 × DRV-P-01, new device never.
	if skip, _ := LivenessOutage(LivenessRandom, d, now, p); !skip {
		t.Fatal("random not skipped")
	}
	old := Driver{LastLivenessAt: now.Add(-10 * 24 * time.Hour)}
	if skip, graced := LivenessOutage(LivenessPeriodic, old, now, p); !skip || !graced {
		t.Fatal("periodic within 2× not graced")
	}
	if skip, _ := LivenessOutage(LivenessPeriodic, Driver{LastLivenessAt: now.Add(-15 * 24 * time.Hour)}, now, p); skip {
		t.Fatal("periodic beyond 2× graced")
	}
	if skip, _ := LivenessOutage(LivenessNewDevice, d, now, p); skip {
		t.Fatal("new device graced")
	}
}

func TestSplitByDayMYT(t *testing.T) {
	start := time.Date(2026, 12, 4, 15, 0, 0, 0, time.UTC) // 23:00 MYT
	got := SplitByDay(start, start.Add(3*time.Hour))
	if got[date("2026-12-04")] != time.Hour || got[date("2026-12-05")] != 2*time.Hour || len(got) != 2 {
		t.Fatalf("split: %v", got)
	}
}

// DRV-BR-19: every reason the server can end a shift for, as the driver's app is told.
func TestShiftEndReason(t *testing.T) {
	for offline, want := range map[string]string{
		OfflineDriver: "", OfflinePending: "", OfflineMissed: "MISSED_OFFERS", OfflineNoSignal: "NO_SIGNAL",
		OfflineHours: "HOURS_REACHED", OfflineDocument: "PAPER_RAN_OUT", OfflineSuspended: "ACCOUNT_STOPPED",
		OfflineDeactivated: "ACCOUNT_STOPPED", OfflineReconciled: "OTHER", "SOMETHING_NEW": "OTHER",
	} {
		if got := ShiftEndReason(offline); got != want {
			t.Errorf("ShiftEndReason(%q) = %q, want %q", offline, got, want)
		}
	}
}
