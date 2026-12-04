// Package rate drives open-loop load: work is started on a fixed schedule whether or not
// earlier work has finished, and each call is given its intended start time so latency is
// measured from the schedule (no coordinated omission).
package rate

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Stage holds a constant rate for a duration.
type Stage struct {
	PerSecond float64
	Duration  time.Duration
}

// ParseStages parses "100:60s,200:60s" into stages.
func ParseStages(s string) ([]Stage, error) {
	var out []Stage
	for part := range strings.SplitSeq(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		r, d, ok := strings.Cut(part, ":")
		if !ok {
			return nil, fmt.Errorf("rate: stage %q is not rate:duration", part)
		}
		ps, err := strconv.ParseFloat(r, 64)
		if err != nil || ps < 0 {
			return nil, fmt.Errorf("rate: bad rate in %q", part)
		}
		dur, err := time.ParseDuration(d)
		if err != nil || dur <= 0 {
			return nil, fmt.Errorf("rate: bad duration in %q", part)
		}
		out = append(out, Stage{PerSecond: ps, Duration: dur})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("rate: no stages")
	}
	return out, nil
}

// Stats reports what the scheduler did.
type Stats struct {
	Started int64
	// Late counts calls that started more than 10 ms after their intended time,
	// because the in-flight cap was reached or the host could not keep up.
	Late int64
}

// Run calls fn on schedule for each stage, with at most maxInFlight calls running.
// When the cap is reached the scheduler waits; the delay shows up in latency because
// fn receives the intended start time. Run returns when all stages finished and all
// calls returned, or ctx is done. stageIdx tells fn which stage the call belongs to.
func Run(ctx context.Context, stages []Stage, maxInFlight int, fn func(ctx context.Context, stageIdx int, intended time.Time)) Stats {
	if maxInFlight <= 0 {
		maxInFlight = 1
	}
	sem := make(chan struct{}, maxInFlight)
	var wg sync.WaitGroup
	var started, late atomic.Int64
	start := time.Now()
	stageStart := start
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
loop:
	for si, st := range stages {
		if st.PerSecond == 0 {
			select {
			case <-ctx.Done():
				break loop
			case <-time.After(time.Until(stageStart.Add(st.Duration))):
			}
			stageStart = stageStart.Add(st.Duration)
			continue
		}
		interval := time.Duration(float64(time.Second) / st.PerSecond)
		n := int64(st.Duration / interval)
		for i := range n {
			intended := stageStart.Add(time.Duration(i) * interval)
			if wait := time.Until(intended); wait > 0 {
				timer.Reset(wait)
				select {
				case <-ctx.Done():
					break loop
				case <-timer.C:
				}
			}
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				break loop
			}
			if time.Since(intended) > 10*time.Millisecond {
				late.Add(1)
			}
			started.Add(1)
			wg.Add(1)
			go func(si int, intended time.Time) {
				defer func() { <-sem; wg.Done() }()
				fn(ctx, si, intended)
			}(si, intended)
		}
		stageStart = stageStart.Add(st.Duration)
	}
	wg.Wait()
	return Stats{Started: started.Load(), Late: late.Load()}
}
