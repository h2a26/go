package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/h2a26/go/internal/clock"
)

type fakeBlocks struct {
	ids  []string
	down bool
}

func (f *fakeBlocks) Blocked(context.Context, string) ([]string, error) {
	if f.down {
		return nil, errors.New("unavailable")
	}
	return f.ids, nil
}

// Trust-safety TSD §13.8: the live answer wins; when it fails, the copy up to an hour old;
// after that, none.
func TestBlockedFallsBackToItsCopy(t *testing.T) {
	f, clk := &fakeBlocks{ids: []string{"d1"}}, clock.NewFake(time.Now())
	s := New(Deps{Blocks: f, Clock: clk})
	ctx := context.Background()
	if b := s.blocked(ctx, "r1"); !b["d1"] {
		t.Fatalf("live: %v", b)
	}
	f.down = true
	clk.Advance(59 * time.Minute)
	if b := s.blocked(ctx, "r1"); !b["d1"] {
		t.Fatalf("copy: %v", b)
	}
	clk.Advance(2 * time.Minute)
	if b := s.blocked(ctx, "r1"); b != nil {
		t.Fatalf("an expired copy was used: %v", b)
	}
	if b := s.blocked(ctx, "r2"); b != nil {
		t.Fatalf("no copy: %v", b)
	}
	f.down, f.ids = false, nil
	if b := s.blocked(ctx, "r1"); len(b) != 0 || b == nil {
		t.Fatalf("an empty live answer: %v", b)
	}
}
