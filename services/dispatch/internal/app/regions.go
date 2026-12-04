package app

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"go.opentelemetry.io/otel/trace"

	"github.com/h2a26/go/internal/obs"
)

// SafetyTick bounds how long a region sleeps, so a wake time missed for any reason costs
// at most this long.
const SafetyTick = time.Second

// Regions runs one Region per dispatch region this pod owns, each on its own goroutine
// (ADR-0009). Ownership follows the job topic's partition assignment: Assigned starts
// actors, Revoked stops them before the partition moves on.
type Regions struct {
	s      *Service
	mu     sync.Mutex
	actors map[int32]*actor
}

type actor struct {
	inbox  chan touch
	cancel context.CancelFunc
	done   chan struct{}
}

type touch struct {
	jobID string
	sc    trace.SpanContext
}

// NewRegions is a pod's region runtime, owning nothing yet.
func (s *Service) NewRegions() *Regions { return &Regions{s: s, actors: map[int32]*actor{}} }

// Owned lists the regions this pod runs.
func (rs *Regions) Owned() []int32 {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	out := make([]int32, 0, len(rs.actors))
	for id := range rs.actors {
		out = append(out, id)
	}
	return out
}

// Assigned starts actors for newly owned regions. ctx bounds their lives (the service's).
func (rs *Regions) Assigned(ctx context.Context, regions []int32) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	for _, id := range regions {
		if _, ok := rs.actors[id]; ok {
			continue
		}
		actx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		a := &actor{inbox: make(chan touch, 1024), cancel: cancel, done: make(chan struct{})}
		rs.actors[id] = a
		go rs.run(actx, id, a)
		slog.InfoContext(ctx, "region assigned", "region", id)
	}
}

// Revoked stops the actors of regions this pod no longer owns and waits for them, so the
// next owner never runs alongside.
func (rs *Regions) Revoked(ctx context.Context, regions []int32) {
	rs.mu.Lock()
	var stopping []*actor
	for _, id := range regions {
		if a, ok := rs.actors[id]; ok {
			a.cancel()
			stopping = append(stopping, a)
			delete(rs.actors, id)
			slog.InfoContext(ctx, "region revoked", "region", id)
		}
	}
	rs.mu.Unlock()
	for _, a := range stopping {
		select {
		case <-a.done:
		case <-ctx.Done():
			return
		}
	}
}

// StopAll stops every actor (shutdown).
func (rs *Regions) StopAll(ctx context.Context) { rs.Revoked(ctx, rs.Owned()) }

// Deliver tells a region's actor that a job changed. A region this pod does not own
// ignores it: its owner reads the job from the database when it takes the region.
func (rs *Regions) Deliver(ctx context.Context, region int32, jobID string) error {
	rs.mu.Lock()
	a, ok := rs.actors[region]
	rs.mu.Unlock()
	if !ok {
		return nil
	}
	select {
	case a.inbox <- touch{jobID: jobID, sc: trace.SpanContextFromContext(ctx)}:
		return nil
	case <-a.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// run is one region's loop: load, then alternate between messages and due work.
func (rs *Regions) run(ctx context.Context, id int32, a *actor) {
	defer close(a.done)
	r := rs.s.NewRegion(id)
	for {
		err := obs.RunJob(ctx, "dispatch region load", r.Load)
		if err == nil {
			break
		}
		slog.WarnContext(ctx, "region load failed; retrying", "region", id, obs.Err(err))
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case t := <-a.inbox:
			rs.touch(ctx, r, t)
		drain:
			for {
				select {
				case t := <-a.inbox:
					rs.touch(ctx, r, t)
				default:
					break drain
				}
			}
		case <-timer.C:
		}
		next := r.Advance(ctx)
		wait := SafetyTick
		if !next.IsZero() {
			wait = min(max(next.Sub(rs.s.now()), 0), SafetyTick)
		}
		timer.Reset(wait)
	}
}

func (rs *Regions) touch(ctx context.Context, r *Region, t touch) {
	tctx := trace.ContextWithRemoteSpanContext(ctx, t.sc)
	if err := r.Touch(tctx, t.jobID); err != nil {
		// The job stays as it was; the next message or a reload of the region fixes it.
		slog.WarnContext(tctx, "job reload failed", obs.TripID(t.jobID), "region", r.ID, obs.Err(err))
	}
}
