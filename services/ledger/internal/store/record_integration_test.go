package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/pgdb/pgtest"
	"github.com/h2a26/go/services/ledger/internal/chart"
	"github.com/h2a26/go/services/ledger/internal/postings"
	"github.com/h2a26/go/services/ledger/internal/store"
	"github.com/h2a26/go/services/ledger/migrations"
)

var myt = time.FixedZone("MYT", 8*60*60)

// clock is a settable store clock.
type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func completedAt(t *testing.T, at time.Time, rider, driver string) (postings.Journal, string) {
	t.Helper()
	trip := uuid.NewString()
	j, err := postings.Completion(&tripv1.FareFinalized{TripId: trip, RiderId: rider, DriverId: driver, PaymentMethod: "pm-1",
		AtMs: at.UnixMilli(),
		Breakdown: &pricingv1.FareBreakdown{RiderTotalMinor: 1860,
			Rider:  &pricingv1.FareLines{BaseMinor: 300, DistanceMinor: 1050, TimeMinor: 450, WaitingMinor: 60},
			Driver: &pricingv1.DriverLines{FareMinor: 1800, WaitingMinor: 60, CommissionMinor: 360}, DriverNetMinor: 1500}})
	if err != nil {
		t.Fatal(err)
	}
	return j, trip
}

// must(f())(t) fails the test on f's error.
func must[T any](v T, err error) func(*testing.T) T {
	return func(t *testing.T) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func wantReason(t *testing.T, err error, reason string) {
	t.Helper()
	if apperr.ReasonOf(err) != reason {
		t.Fatalf("want %s, got %v", reason, err)
	}
}

func TestDailyCloseAndLateEvents(t *testing.T) {
	pool := pgtest.ServicePool(t, migrations.FS)
	clk := &clock{t: time.Date(2026, 12, 5, 9, 0, 0, 0, myt)}
	s := store.Store{Pool: pool, Now: clk.now}
	ctx := context.Background()
	rider, driver := uuid.NewString(), uuid.NewString()
	done, trip := completedAt(t, time.Date(2026, 12, 5, 9, 0, 0, 0, myt), rider, driver)
	if p := must(s.Post(ctx, done))(t); p.AccountingDate != "2026-12-05" || p.LateFor != "" {
		t.Fatalf("%+v", p)
	}

	// Not due until 00:30 on the 6th (PAY-P-16 = 30 min).
	margin := 30 * time.Minute
	if days := must(s.CloseDue(ctx, time.Date(2026, 12, 6, 0, 29, 0, 0, myt), margin))(t); len(days) != 0 {
		t.Fatalf("closed early: %v", days)
	}
	if days := must(s.CloseDue(ctx, time.Date(2026, 12, 6, 0, 31, 0, 0, myt), margin))(t); len(days) != 1 || days[0] != "2026-12-05" {
		t.Fatalf("closed %v", days)
	}
	before := must(s.TrialBalance(ctx, "2026-12-05"))(t)
	if !before.Final || before.Debit != before.Credit || before.Debit == 0 {
		t.Fatalf("trial balance of the closed day: %+v", before)
	}

	// The capture for the 5th arrives after the 5th closed: booked on the 6th, marked late.
	capture := must(postings.Capture(&paymentsv1.ChargeCaptured{ChargeId: uuid.NewString(), TripId: trip, RiderId: rider,
		Psp: "devpsp", AmountMinor: 1860, AtMs: time.Date(2026, 12, 5, 23, 50, 0, 0, myt).UnixMilli()}))(t)
	if p := must(s.Post(ctx, capture))(t); p.AccountingDate != "2026-12-06" || p.LateFor != "2026-12-05" {
		t.Fatalf("late capture: %+v", p)
	}
	after := must(s.TrialBalance(ctx, "2026-12-05"))(t)
	if after.Debit != before.Debit || len(after.Rows) != len(before.Rows) {
		t.Fatalf("a closed day changed: %+v vs %+v", after, before)
	}
	if _, err := pool.Exec(ctx, "UPDATE ledger_days SET journals = 0"); err == nil {
		t.Fatal("a closed day was edited")
	}

	days := must(s.CloseDue(ctx, time.Date(2026, 12, 7, 0, 31, 0, 0, myt), margin))(t)
	if len(days) != 1 {
		t.Fatalf("closed %v", days)
	}
	listed := must(s.Days(ctx, "2026-12-05", "2026-12-07"))(t)
	if len(listed) != 3 || !listed[1].Closed || listed[1].Late != 1 || listed[1].Journals != 1 || listed[2].Closed {
		t.Fatalf("days: %+v", listed)
	}

	// The statements balance: assets = liabilities + equity + earnings to date.
	st := must(s.Statements(ctx, "2026-12-01", "2026-12-06"))(t)
	if !st.Final || st.Assets != st.Liabilities+st.Equity+st.EarningsToDate || st.Revenue != 360 || st.EarningsToDate != 360 {
		t.Fatalf("statements: %+v", st)
	}
	// The rider owes nothing once captured; the clearing account holds the money.
	if st.Assets != 1860 || st.Liabilities != 1500 {
		t.Fatalf("balance sheet: %+v", st)
	}
}

func TestAdjustmentsAreFourEyes(t *testing.T) {
	pool := pgtest.ServicePool(t, migrations.FS)
	s := store.Store{Pool: pool}
	ctx := context.Background()
	f1, f2 := uuid.NewString(), uuid.NewString()

	opening := store.Adjustment{RequestID: "open-1", Kind: store.KindManual, Reason: "OPENING_BALANCE",
		Note: "Opening balance of the operating account", ProposedBy: f1, Lines: []store.AdjustmentLine{
			{Account: postings.Bank("operating"), Side: "D", Amount: 1_000_000_00},
			{Account: postings.EquityOpening, Side: "C", Amount: 1_000_000_00}}}
	a := must(s.ProposeAdjustment(ctx, opening))(t)
	if again := must(s.ProposeAdjustment(ctx, opening))(t); again.ID != a.ID || a.State != store.StatePending {
		t.Fatalf("retried proposal: %+v %+v", again, a)
	}
	_, err := s.ApproveAdjustment(ctx, f1, a.ID, "")
	wantReason(t, err, store.ReasonSameStaff)
	posted := must(s.ApproveAdjustment(ctx, f2, a.ID, "checked against the bank letter"))(t)
	if posted.State != store.StatePosted || posted.DecidedBy != f2 {
		t.Fatalf("%+v", posted)
	}
	if again := must(s.ApproveAdjustment(ctx, f2, a.ID, ""))(t); again.State != store.StatePosted {
		t.Fatal("retried approval")
	}
	_, err = s.RejectAdjustment(ctx, f1, a.ID, "")
	wantReason(t, err, store.ReasonAdjustmentDecided)
	j := must(s.Journal(ctx, posted.Ref()))(t)
	if j.Type != store.TypeManual || len(j.Entries) != 2 {
		t.Fatalf("%+v", j)
	}

	refused := map[string]store.Adjustment{
		postings.ReasonUnknownAccount: {Lines: []store.AdjustmentLine{{Account: "expense:office", Side: "D", Amount: 5}, {Account: postings.Bank("operating"), Side: "C", Amount: 5}}},
		postings.ReasonUnbalanced:     {Lines: []store.AdjustmentLine{{Account: postings.ExpensePromo, Side: "D", Amount: 5}, {Account: postings.Bank("operating"), Side: "C", Amount: 4}}},
		"":                            {Lines: []store.AdjustmentLine{{Account: postings.RiderReceivable(uuid.NewString()), Side: "D", Amount: 5}, {Account: postings.Suspense, Side: "C", Amount: 5}}},
	}
	for reason, bad := range refused {
		bad.RequestID, bad.Kind, bad.Reason, bad.Note, bad.ProposedBy = uuid.NewString(), store.KindManual, "CORRECTION", "a test correction", f1
		_, err := s.ProposeAdjustment(ctx, bad)
		if err == nil || apperr.ReasonOf(err) != reason {
			t.Errorf("want %q: %v", reason, err)
		}
	}

	// Reversing a trip's completion puts the driver's payable back and shows on earnings.
	rider, driver := uuid.NewString(), uuid.NewString()
	done, _ := completedAt(t, time.Now(), rider, driver)
	must(s.Post(ctx, done))(t)
	rev := store.Adjustment{RequestID: "rev-1", Kind: store.KindReversal, ReversesRef: done.Ref, Reason: "DUPLICATE_POSTING",
		Note: "Trip was posted against the wrong driver", ProposedBy: f2}
	r := must(s.ProposeAdjustment(ctx, rev))(t)
	second := rev
	second.RequestID, second.ProposedBy = "rev-2", f1
	_, err = s.ProposeAdjustment(ctx, second)
	wantReason(t, err, store.ReasonAlreadyReversed)
	must(s.ApproveAdjustment(ctx, f1, r.ID, ""))(t)
	pos := must(s.DriverPosition(ctx, driver))(t)
	if pos.Payable != 0 {
		t.Fatalf("payable after reversal: %+v", pos)
	}
	var adj int64
	if err := pool.QueryRow(ctx, "SELECT coalesce(sum(amount_minor), 0) FROM driver_earnings_daily WHERE driver_id = $1 AND line_kind = 'ADJUSTMENT'",
		driver).Scan(&adj); err != nil || adj != -1500 {
		t.Fatalf("earnings adjustment %d %v", adj, err)
	}
	_, err = s.ProposeAdjustment(ctx, second)
	wantReason(t, err, store.ReasonAlreadyReversed)
	back := store.Adjustment{RequestID: "rev-3", Kind: store.KindReversal, ReversesRef: r.Ref(), Reason: "CORRECTION",
		Note: "Undo the reversal of the trip", ProposedBy: f1}
	_, err = s.ProposeAdjustment(ctx, back)
	wantReason(t, err, store.ReasonNotReversible)

	if tb, err := s.NetOfAllEntries(ctx); err != nil || tb != 0 {
		t.Fatalf("trial balance %d %v", tb, err)
	}
	pending := must(s.Adjustments(ctx, store.StatePosted, 10))(t)
	if len(pending) != 2 {
		t.Fatalf("posted adjustments: %d", len(pending))
	}
}

func TestMonthCloseAndHistory(t *testing.T) {
	pool := pgtest.ServicePool(t, migrations.FS)
	s := store.Store{Pool: pool}
	ctx := context.Background()
	f1, f2 := uuid.NewString(), uuid.NewString()
	rider, driver := uuid.NewString(), uuid.NewString()
	for _, day := range []int{10, 10, 20} {
		j, _ := completedAt(t, time.Date(2026, 11, day, 12, 0, 0, 0, myt), rider, driver)
		must(s.Post(ctx, j))(t)
	}
	_, err := s.ProposeMonthClose(ctx, f1, "2026-11")
	wantReason(t, err, store.ReasonMonthNotReady)
	days := must(s.CloseDue(ctx, time.Date(2026, 12, 1, 1, 0, 0, 0, myt), 30*time.Minute))(t)
	if len(days) != 21 || days[20] != "2026-11-30" {
		t.Fatalf("closed %d days: %v", len(days), days)
	}
	// Month close also needs a clean reconciliation since the month ended (PAY-BR-26).
	_, err = s.ProposeMonthClose(ctx, f1, "2026-11")
	wantReason(t, err, store.ReasonReconNotCurrent)
	if err := s.ReportReconStatus(ctx, []store.ReconDay{{Date: "2026-11-15", Count: 1, Minor: 500},
		{Date: "2026-12-02", Count: 2, Minor: 900}}); err != nil {
		t.Fatal(err)
	}
	_, err = s.ProposeMonthClose(ctx, f1, "2026-11")
	wantReason(t, err, store.ReasonReconBreaksOpen)
	tolerant := store.Store{Pool: pool, Settings: func() chart.Settings {
		c := chart.DefaultSettings()
		c.ReconToleranceMinor = 500
		return c
	}}
	must(tolerant.ProposeMonthClose(ctx, f1, "2026-11"))(t)
	if err := s.ReportReconStatus(ctx, []store.ReconDay{{Date: "2026-12-02", Count: 2, Minor: 900}}); err != nil {
		t.Fatal(err)
	}
	must(s.ProposeMonthClose(ctx, f1, "2026-11"))(t)
	_, err = s.ApproveMonthClose(ctx, f1, "2026-11")
	wantReason(t, err, store.ReasonSameStaff)
	if m := must(s.ApproveMonthClose(ctx, f2, "2026-11"))(t); m.State != "CLOSED" || m.ApprovedBy != f2 {
		t.Fatalf("%+v", m)
	}
	_, err = s.ProposeMonthClose(ctx, f1, "2026-12")
	wantReason(t, err, store.ReasonMonthNotReady)

	// Three completions of RM 15 each (several lines each), paged two at a time: the running
	// balance carries across pages and ends at what the driver is owed.
	code := postings.DriverPayable(driver)
	var all []store.HistoryEntry
	token := ""
	for pages := 0; ; pages++ {
		p := must(s.AccountHistory(ctx, code, "2026-11-01", "2026-11-30", token, 2))(t)
		if p.Opening != 0 || len(p.Entries) > 2 || pages > 20 {
			t.Fatalf("page %d: %+v", pages, p)
		}
		all = append(all, p.Entries...)
		if token = p.Next; token == "" {
			break
		}
	}
	last := all[len(all)-1]
	if len(all) < 6 || last.Running != -4500 || last.AccountingDate != "2026-11-20" {
		t.Fatalf("history: %d entries, last %+v", len(all), last)
	}
	late := must(s.AccountHistory(ctx, code, "2026-11-15", "2026-11-30", "", 10))(t)
	if late.Opening != -3000 || late.Entries[len(late.Entries)-1].Running != -4500 {
		t.Fatalf("opening from the close: %+v", late)
	}
}
