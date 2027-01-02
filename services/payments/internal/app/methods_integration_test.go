package app_test

import (
	"context"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/services/payments/internal/domain"
)

// defaults gives the owner's cards, the default first, and fails when they have cards without exactly one default.
func (e *env) defaults(t *testing.T, owner string) []string {
	t.Helper()
	ms, err := e.svc.ListMethods(context.Background(), owner)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	n := 0
	for _, m := range ms {
		ids = append(ids, m.ID)
		if m.Default {
			n++
		}
	}
	if len(ms) > 0 && (n != 1 || !ms[0].Default) {
		t.Fatalf("%d defaults of %d cards", n, len(ms))
	}
	return ids
}

// PAY-BR-35.
func TestThereIsAlwaysOneDefaultCard(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	rider := uuid.NewString()
	a := e.addCard(t, rider, "4111 1111 1111 1111")
	e.clk.Advance(1e9)
	b := e.addCard(t, rider, "4111 1111 1111 1111")
	e.clk.Advance(1e9)
	c := e.addCard(t, rider, "4111 1111 1111 1111")
	if got := e.defaults(t, rider); got[0] != a {
		t.Fatal("the first card is not the default")
	}
	for range 2 { // again changes nothing
		if err := e.svc.SetDefault(ctx, rider, b); err != nil {
			t.Fatal(err)
		}
		if got := e.defaults(t, rider); got[0] != b {
			t.Fatal("the chosen card is not the default")
		}
	}
	other := uuid.NewString()
	for _, err := range []error{e.svc.SetDefault(ctx, other, a), e.svc.SetDefault(ctx, rider, other), e.svc.SetDefault(ctx, rider, "x")} {
		if apperr.ReasonOf(err) != domain.ReasonMethodNotFound {
			t.Fatalf("not theirs: %v", err)
		}
	}

	// The card added last follows a removed default; removing another card changes nothing.
	if err := e.svc.RemoveMethod(ctx, rider, b); err != nil {
		t.Fatal(err)
	}
	if got := e.defaults(t, rider); got[0] != c || len(got) != 2 {
		t.Fatalf("after the default went: %v", got)
	}
	if err := e.svc.SetDefault(ctx, rider, b); apperr.ReasonOf(err) != domain.ReasonMethodNotFound {
		t.Fatalf("a removed card became the default: %v", err)
	}
	if err := e.svc.RemoveMethod(ctx, rider, a); err != nil {
		t.Fatal(err)
	}
	if got := e.defaults(t, rider); got[0] != c {
		t.Fatal("the default moved without need")
	}
	if err := e.svc.RemoveMethod(ctx, rider, c); err != nil {
		t.Fatal(err)
	}
	if got := e.defaults(t, rider); len(got) != 0 {
		t.Fatalf("cards left: %v", got)
	}
}

// Changes at the same moment, as from two phones, end with one default.
func TestDefaultCardChangesAtOnce(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	rider := uuid.NewString()
	var ids []string
	for range 5 {
		ids = append(ids, e.addCard(t, rider, "4111 1111 1111 1111"))
		e.clk.Advance(1e9)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 40)
	for i := range 40 {
		wg.Go(func() {
			if i == 20 {
				errs <- e.svc.RemoveMethod(ctx, rider, ids[0])
				return
			}
			errs <- e.svc.SetDefault(ctx, rider, ids[1+i%4])
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := e.defaults(t, rider); len(got) != 4 {
		t.Fatalf("cards: %v", got)
	}
}
