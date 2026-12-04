package rate

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseStages(t *testing.T) {
	st, err := ParseStages("100:2s, 50.5:500ms")
	if err != nil || len(st) != 2 || st[1].PerSecond != 50.5 || st[1].Duration != 500*time.Millisecond {
		t.Fatal(st, err)
	}
	for _, bad := range []string{"", "100", "x:1s", "10:-1s", "-1:1s"} {
		if _, err := ParseStages(bad); err == nil {
			t.Errorf("%q should fail", bad)
		}
	}
}

func TestRunCountsAndOpenLoop(t *testing.T) {
	var calls atomic.Int64
	var maxLag atomic.Int64
	st := Run(context.Background(), []Stage{{PerSecond: 200, Duration: 500 * time.Millisecond}}, 1000,
		func(_ context.Context, _ int, intended time.Time) {
			calls.Add(1)
			if lag := int64(time.Since(intended)); lag > maxLag.Load() {
				maxLag.Store(lag)
			}
			time.Sleep(50 * time.Millisecond) // slow calls must not slow the schedule
		})
	if st.Started != 100 || calls.Load() != 100 {
		t.Fatalf("started %d calls %d", st.Started, calls.Load())
	}
	if time.Duration(maxLag.Load()) > 30*time.Millisecond {
		t.Fatalf("schedule lagged %v", time.Duration(maxLag.Load()))
	}
}

func TestRunCapMakesCallsLate(t *testing.T) {
	st := Run(context.Background(), []Stage{{PerSecond: 100, Duration: 300 * time.Millisecond}}, 1,
		func(context.Context, int, time.Time) { time.Sleep(30 * time.Millisecond) })
	if st.Late == 0 {
		t.Fatal("expected late starts with an in-flight cap of 1")
	}
}

func TestRunCancel(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	begin := time.Now()
	Run(ctx, []Stage{{PerSecond: 10, Duration: time.Hour}}, 10, func(context.Context, int, time.Time) {})
	if time.Since(begin) > time.Second {
		t.Fatal("Run did not stop on cancel")
	}
}
