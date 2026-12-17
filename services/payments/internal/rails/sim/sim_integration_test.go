package sim_test

import (
	"context"
	"testing"
	"time"

	"github.com/h2a26/go/internal/pgdb/pgtest"
	"github.com/h2a26/go/services/payments/internal/rails"
	"github.com/h2a26/go/services/payments/internal/rails/railtest"
	"github.com/h2a26/go/services/payments/internal/rails/sim"
)

var myt = time.FixedZone("MYT", 8*60*60)

func newStore(t *testing.T, now *time.Time) *sim.Store {
	t.Helper()
	pool := pgtest.ServicePool(t, nil)
	if err := sim.Migrate(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	return &sim.Store{Pool: pool, Now: func() time.Time { return *now }}
}

func TestSimulatorsPassTheContract(t *testing.T) {
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, myt) // a Friday
	s := newStore(t, &now)
	ctx := context.Background()
	railtest.Settlements(t, sim.Settlements{Store: s, Name: "devpsp"}, func(t *testing.T) []string {
		for _, op := range []struct {
			ref, kind string
			amount    int64
			at        time.Time
		}{
			{"devpay_1", rails.Payment, 2000, now.Add(-26 * time.Hour)},
			{"devref_1", rails.Refund, 500, now.Add(-25 * time.Hour)},
			{"devpay_2", rails.Payment, 999, now.Add(-time.Hour)},
		} {
			if err := s.RecordOp(ctx, "devpsp", op.ref, op.kind, op.amount, op.at); err != nil {
				t.Fatal(err)
			}
		}
		// The nightly batch takes yesterday's (Thursday's) two, paid the next business day,
		// today; the sandbox takes today's.
		if id, err := s.CutDaily(ctx, "devpsp"); err != nil || id != "devpsp-2026-12-18-0001" {
			t.Fatalf("daily cut %q %v", id, err)
		}
		if id, err := s.CutDaily(ctx, "devpsp"); err != nil || id != "" {
			t.Fatalf("a second daily cut %q %v", id, err)
		}
		if id, err := s.Cut(ctx, "devpsp", now, "2026-12-18"); err != nil || id != "devpsp-2026-12-18-0002" {
			t.Fatalf("sandbox cut %q %v", id, err)
		}
		return []string{"devpay_1", "devref_1", "devpay_2"}
	})
	b, err := sim.Settlements{Store: s, Name: "devpsp"}.Batch(ctx, "devpsp-2026-12-18-0001")
	if err != nil || b.ValueDate != "2026-12-18" || b.Net() != (2000-30)+(-500) {
		t.Fatalf("nightly batch %+v %v", b, err)
	}
	railtest.BankStatements(t, sim.Bank{Store: s}, "2026-12-18", func(t *testing.T) (string, int64) {
		if _, err := s.Credit(ctx, sim.Operating, 1234, "someone paid us"); err != nil {
			t.Fatal(err)
		}
		return sim.Operating, 1234
	})
	// Today's statement carries both batches' payouts under their IDs; a batch cut on a
	// Friday night is paid on Monday.
	st, err := sim.Bank{Store: s}.Statement(ctx, sim.Operating, "2026-12-18")
	byRef := map[string]int64{}
	for _, l := range st.Lines {
		byRef[l.Reference] = l.Amount
	}
	if err != nil || len(st.Lines) != 3 || byRef["devpsp-2026-12-18-0001"] != 1470 || byRef["devpsp-2026-12-18-0002"] != 999-15 ||
		st.Opening != 0 {
		t.Fatalf("today %+v %v", st, err)
	}
	now = time.Date(2026, 12, 19, 1, 0, 0, 0, myt)
	if err := s.RecordOp(ctx, "devpsp", "devpay_3", rails.Payment, 100, now.Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	id, err := s.CutDaily(ctx, "devpsp")
	if b, _ := (sim.Settlements{Store: s, Name: "devpsp"}).Batch(ctx, id); err != nil || b.ValueDate != "2026-12-21" {
		t.Fatalf("Friday's batch %q %+v %v", id, b, err)
	}
}

func TestPayoutRailPassesTheContract(t *testing.T) {
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, myt) // a Friday
	s := newStore(t, &now)
	ctx := context.Background()
	for acct, holder := range map[string]string{"1234560001": "AMINAH BINTI ALI", "1234560002": "TAN WEI MING",
		"1234560003": "RAJESH A/L KUMAR"} {
		if err := s.AddPayee(ctx, "MBB", acct, holder); err != nil {
			t.Fatal(err)
		}
	}
	railtest.PayoutRail(t, sim.PayoutRail{Store: s, Name: "simrail"}, railtest.PayoutSetup{
		Paid:        rails.PayoutItem{BankCode: "MBB", Account: "1234560001", Holder: "AMINAH BINTI ALI", Amount: 6500},
		Failing:     rails.PayoutItem{BankCode: "MBB", Account: "1234560002", Holder: "TAN WEI MING", Amount: 1200},
		Returning:   rails.PayoutItem{BankCode: "MBB", Account: "1234560003", Holder: "RAJESH A/L KUMAR", Amount: 3000},
		UnknownBank: "MBB", Unknown: "9999999999",
		Advance: func(t *testing.T) {
			if err := s.ProcessPayouts(ctx); err != nil {
				t.Fatal(err)
			}
			now = now.Add(24 * time.Hour) // Saturday and Sunday pass; the return comes on Monday
		},
	})
	// The bank shows each payment, its fee and the return.
	var paid, fees, returned int64
	if err := s.Pool.QueryRow(ctx, `SELECT
			coalesce(sum(amount_minor) FILTER (WHERE amount_minor < 0 AND reference NOT LIKE '%:fee'), 0),
			coalesce(sum(amount_minor) FILTER (WHERE reference LIKE '%:fee'), 0),
			coalesce(sum(amount_minor) FILTER (WHERE reference LIKE 'return:%'), 0)
		FROM sim_bank_lines WHERE account = 'operating'`).Scan(&paid, &fees, &returned); err != nil {
		t.Fatal(err)
	}
	if paid != -(6500+3000) || fees != -2*sim.DefaultPayoutFee || returned != 3000 {
		t.Fatalf("bank: paid %d, fees %d, returned %d", paid, fees, returned)
	}
}
