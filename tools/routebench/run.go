package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sort"
	"sync"
	"sync/atomic"
	"text/tabwriter"
	"time"

	"github.com/h2a26/go/tools/internal/rate"
	"github.com/h2a26/go/tools/internal/stats"
	"github.com/h2a26/go/tools/internal/valhalla"
)

// Load is the schedule for one request kind against one Valhalla pool.
type Load struct {
	Kind   string
	Target string
	Stages []rate.Stage
}

// StageResult is what one stage of one kind measured.
type StageResult struct {
	Kind         string           `json:"kind"`
	Stage        int              `json:"stage"`
	TargetPerS   float64          `json:"target_per_s"`
	DurationS    float64          `json:"duration_s"`
	AchievedPerS float64          `json:"achieved_per_s"`
	Late         int64            `json:"late_starts"`
	Latency      stats.Summary    `json:"latency_ok"`
	Errors       map[string]int64 `json:"errors"`
	ErrorRate    float64          `json:"error_rate"`
}

// Results is the JSON report.
type Results struct {
	StartedAt time.Time     `json:"started_at"`
	Note      string        `json:"note,omitempty"`
	Stages    []StageResult `json:"stages"`
}

type stageAcc struct {
	ok   *stats.Histogram
	mu   sync.Mutex
	errs map[string]int64
}

func classify(err error) string {
	var ve *valhalla.Error
	var ne net.Error
	switch {
	case errors.As(err, &ve) && ve.Status >= 500:
		return "http_5xx"
	case errors.As(err, &ve):
		return "http_4xx"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return "timeout"
	default:
		return "transport"
	}
}

func call(ctx context.Context, c *valhalla.Client, r Request) error {
	switch r.Kind {
	case "matrix":
		_, err := c.Matrix(ctx, r.Sources, r.Targets, r.Costing)
		return err
	case "route":
		_, err := c.Route(ctx, r.Locations, r.Costing, r.DepartAt)
		return err
	case "trace":
		pts := make([]valhalla.TracePoint, len(r.Shape))
		var acc float64
		for i, p := range r.Shape {
			pts[i] = valhalla.TracePoint{Point: p.Point, Time: p.T}
			acc = max(acc, p.AccuracyM)
		}
		_, err := c.TraceAttributes(ctx, pts, r.Costing, valhalla.TraceOptions{GPSAccuracyM: max(5, acc)})
		return err
	}
	return fmt.Errorf("unknown kind %q", r.Kind)
}

// runLoads runs every load at the same time and returns per-stage results.
func runLoads(ctx context.Context, loads []Load, reqs map[string][]Request, timeout time.Duration, maxInFlight, conns int, progress io.Writer) ([]StageResult, error) {
	for _, l := range loads {
		if len(reqs[l.Kind]) == 0 {
			return nil, fmt.Errorf("no %s requests in the request set", l.Kind)
		}
	}
	var (
		wg  sync.WaitGroup
		mu  sync.Mutex
		out []StageResult
		ops atomic.Int64
	)
	stop := make(chan struct{})
	if progress != nil {
		go func() {
			t := time.NewTicker(10 * time.Second)
			defer t.Stop()
			var last int64
			for {
				select {
				case <-stop:
					return
				case <-t.C:
					n := ops.Load()
					fmt.Fprintf(progress, "%s  %d calls (%.0f/s)\n", time.Now().Format("15:04:05"), n, float64(n-last)/10)
					last = n
				}
			}
		}()
	}
	for _, l := range loads {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c := valhalla.NewClient(l.Target, conns)
			list := reqs[l.Kind]
			accs := make([]*stageAcc, len(l.Stages))
			for i := range accs {
				accs[i] = &stageAcc{ok: stats.New(), errs: map[string]int64{}}
			}
			var next atomic.Int64
			st := rate.Run(ctx, l.Stages, maxInFlight, func(ctx context.Context, si int, intended time.Time) {
				r := list[int(next.Add(1)-1)%len(list)]
				cctx, cancel := context.WithTimeout(ctx, timeout)
				err := call(cctx, c, r)
				cancel()
				ops.Add(1)
				a := accs[si]
				if err != nil {
					a.mu.Lock()
					a.errs[classify(err)]++
					a.mu.Unlock()
					return
				}
				a.ok.Record(time.Since(intended))
			})
			mu.Lock()
			defer mu.Unlock()
			for i, s := range l.Stages {
				a := accs[i]
				var nerr int64
				for _, v := range a.errs {
					nerr += v
				}
				total := int64(a.ok.Count()) + nerr
				res := StageResult{
					Kind: l.Kind, Stage: i, TargetPerS: s.PerSecond, DurationS: s.Duration.Seconds(),
					AchievedPerS: float64(total) / s.Duration.Seconds(), Latency: a.ok.Summarize(), Errors: a.errs,
				}
				if total > 0 {
					res.ErrorRate = float64(nerr) / float64(total)
				}
				if i == len(l.Stages)-1 {
					res.Late = st.Late // the scheduler reports lateness per load, attached to its last stage
				}
				out = append(out, res)
			}
		}()
	}
	wg.Wait()
	close(stop)
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Stage < out[j].Stage
	})
	return out, nil
}

func printTable(w io.Writer, rs []StageResult) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(tw, "kind\tstage\ttarget/s\tachieved/s\tp50 ms\tp99 ms\tp99.9 ms\tmax ms\terrors\t")
	for _, r := range rs {
		fmt.Fprintf(tw, "%s\t%d\t%.0f\t%.1f\t%.1f\t%.1f\t%.1f\t%.1f\t%.2f%%\t\n", r.Kind, r.Stage, r.TargetPerS, r.AchievedPerS,
			r.Latency.P50Ms, r.Latency.P99Ms, r.Latency.P999Ms, r.Latency.MaxMs, 100*r.ErrorRate)
	}
	tw.Flush()
}
