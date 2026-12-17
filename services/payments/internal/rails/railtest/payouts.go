package railtest

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/services/payments/internal/rails"
)

// PayoutSetup is what the payout-rail suite needs from an adapter's test: three payees the
// rail knows (one paid, one whose transfer fails, one returned after it is paid), an
// account it does not know, and a way to move the rail on (time, a processing run).
type PayoutSetup struct {
	Paid, Failing, Returning rails.PayoutItem
	UnknownBank, Unknown     string
	// Advance moves the rail on one step; the suite calls it until every transfer has its
	// outcome, at most 5 times.
	Advance func(t *testing.T)
}

// PayoutRail checks a payout rail (TSD §5.14): the name check, idempotent submission, one
// outcome per transfer, a return only after a payment, and events in order.
func PayoutRail(t *testing.T, r rails.PayoutRail, s PayoutSetup) {
	t.Helper()
	ctx := context.Background()
	if r.Rail() == "" {
		t.Fatal("the adapter has no rail name")
	}
	for _, it := range []rails.PayoutItem{s.Paid, s.Failing, s.Returning} {
		if holder, err := r.CheckName(ctx, it.BankCode, it.Account); err != nil || holder == "" {
			t.Fatalf("CheckName(%s): %q %v", it.Account, holder, err)
		}
	}
	if _, err := r.CheckName(ctx, s.UnknownBank, s.Unknown); apperr.KindOf(err) != apperr.NotFound ||
		apperr.ReasonOf(err) != rails.ReasonAccountNotFound {
		t.Errorf("an unknown account: %v, want NotFound %s", err, rails.ReasonAccountNotFound)
	}

	start := last(t, r, 0)
	want := map[string]string{}
	for i, it := range []*rails.PayoutItem{&s.Paid, &s.Failing, &s.Returning} {
		it.Ref = "railtest:" + uuid.NewString()
		ref, err := r.Submit(ctx, *it)
		if err != nil || ref == "" {
			t.Fatalf("Submit: %q %v", ref, err)
		}
		if again, err := r.Submit(ctx, *it); err != nil || again != ref {
			t.Errorf("a resubmission answered %q %v, want %q", again, err, ref)
		}
		changed := *it
		changed.Amount++
		if _, err := r.Submit(ctx, changed); apperr.KindOf(err) != apperr.Invalid {
			t.Errorf("the same reference with another amount: %v, want Invalid", err)
		}
		want[it.Ref] = []string{rails.PayoutPaid, rails.PayoutFailed, rails.PayoutReturned}[i]
	}

	seen := map[string][]string{}
	after := start
	for step := 0; step < 5 && !done(seen, want); step++ {
		s.Advance(t)
		evs, err := r.Events(ctx, after)
		if err != nil {
			t.Fatalf("Events: %v", err)
		}
		for _, e := range evs {
			if e.Seq <= after {
				t.Fatalf("events out of order: %d after %d", e.Seq, after)
			}
			after = e.Seq
			if _, ok := want[e.Ref]; !ok {
				continue // another test's transfer
			}
			if _, err := time.Parse(time.DateOnly, e.ValueDate); err != nil || e.ProviderRef == "" || e.Fee < 0 {
				t.Errorf("event %+v", e)
			}
			prev := seen[e.Ref]
			switch e.State {
			case rails.PayoutPaid, rails.PayoutFailed:
				if len(prev) != 0 {
					t.Errorf("%s: %s after %v", e.Ref, e.State, prev)
				}
			case rails.PayoutReturned:
				if len(prev) != 1 || prev[0] != rails.PayoutPaid {
					t.Errorf("%s: returned after %v", e.Ref, prev)
				}
			default:
				t.Errorf("%s: unknown state %s", e.Ref, e.State)
			}
			seen[e.Ref] = append(prev, e.State)
		}
	}
	if !done(seen, want) {
		t.Fatalf("outcomes %v, want %v", seen, want)
	}
	if more, err := r.Events(ctx, after); err != nil || len(more) != 0 {
		t.Errorf("events after the last: %v %v", more, err)
	}
}

func last(t *testing.T, r rails.PayoutRail, after int64) int64 {
	t.Helper()
	for {
		evs, err := r.Events(context.Background(), after)
		if err != nil {
			t.Fatalf("Events: %v", err)
		}
		if len(evs) == 0 {
			return after
		}
		after = evs[len(evs)-1].Seq
	}
}

func done(seen map[string][]string, want map[string]string) bool {
	for ref, final := range want {
		s := seen[ref]
		if len(s) == 0 || s[len(s)-1] != final {
			return false
		}
	}
	return true
}
