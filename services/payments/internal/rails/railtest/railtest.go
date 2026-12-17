// Package railtest is the contract test suite of the rails ports (ADR-0021 D3): every
// adapter, simulated or a vendor's, must pass it before reconciliation reads it.
package railtest

import (
	"context"
	"testing"
	"time"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/services/payments/internal/rails"
)

// Settlements checks an acquirer's settlement side. seed makes the rail settle some
// payments and refunds and returns their references once a batch holds them.
func Settlements(t *testing.T, a rails.Settlements, seed func(t *testing.T) []string) {
	t.Helper()
	ctx := context.Background()
	if a.Rail() == "" {
		t.Fatal("the adapter has no rail name")
	}
	want := seed(t)
	hs, err := a.Batches(ctx, "")
	if err != nil {
		t.Fatalf("Batches: %v", err)
	}
	seen := map[string]int{}
	for i, h := range hs {
		if i > 0 && h.ID <= hs[i-1].ID {
			t.Errorf("batches not in ascending order: %q after %q", h.ID, hs[i-1].ID)
		}
		if _, err := time.Parse(time.DateOnly, h.ValueDate); err != nil {
			t.Errorf("batch %s: value date %q", h.ID, h.ValueDate)
		}
		b, err := a.Batch(ctx, h.ID)
		if err != nil {
			t.Fatalf("Batch(%s): %v", h.ID, err)
		}
		if b.ID != h.ID || b.ValueDate != h.ValueDate || len(b.Lines) == 0 {
			t.Errorf("batch %s: header %+v, %d lines", h.ID, b.BatchHeader, len(b.Lines))
		}
		for _, l := range b.Lines {
			seen[l.Ref]++
			net := l.Gross - l.Fee
			if l.Kind == rails.Refund {
				net = -l.Gross - l.Fee
			}
			if (l.Kind != rails.Payment && l.Kind != rails.Refund) || l.Ref == "" || l.Gross <= 0 || l.Fee < 0 || l.Net != net {
				t.Errorf("batch %s: line %+v", h.ID, l)
			}
		}
	}
	for _, ref := range want {
		if seen[ref] != 1 {
			t.Errorf("%s settled %d times, want once", ref, seen[ref])
		}
	}
	if len(hs) > 0 {
		if more, err := a.Batches(ctx, hs[len(hs)-1].ID); err != nil || len(more) != 0 {
			t.Errorf("Batches after the last: %v %v", more, err)
		}
	}
	if _, err := a.Batch(ctx, "no-such-batch"); apperr.KindOf(err) != apperr.NotFound {
		t.Errorf("an unknown batch: %v, want NotFound", err)
	}
}

// BankStatements checks a bank's statements. seed books money into one of the platform's
// accounts today and returns the account and the amount.
func BankStatements(t *testing.T, b rails.BankStatements, today string, seed func(t *testing.T) (string, int64)) {
	t.Helper()
	ctx := context.Background()
	acct, amount := seed(t)
	known := false
	for _, a := range b.Accounts() {
		known = known || a == acct
	}
	if !known {
		t.Fatalf("account %q not among %v", acct, b.Accounts())
	}
	st, err := b.Statement(ctx, acct, today)
	if err != nil {
		t.Fatalf("Statement: %v", err)
	}
	sum, found, refs := st.Opening, false, map[string]bool{}
	for _, l := range st.Lines {
		sum += l.Amount
		found = found || l.Amount == amount
		if l.Ref == "" || refs[l.Ref] || l.ValueDate != today || l.Amount == 0 {
			t.Errorf("line %+v", l)
		}
		refs[l.Ref] = true
	}
	if st.Account != acct || st.Date != today || sum != st.Closing || !found {
		t.Errorf("statement %+v: lines add to %d, seeded %d found %v", st, sum, amount, found)
	}
	d, _ := time.Parse(time.DateOnly, today)
	if _, err := b.Statement(ctx, acct, d.AddDate(0, 0, 1).Format(time.DateOnly)); apperr.KindOf(err) != apperr.FailedPrecondition {
		t.Errorf("tomorrow's statement: %v, want FailedPrecondition", err)
	}
}
