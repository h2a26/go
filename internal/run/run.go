// Package run is a service's process lifecycle (conventions §8): background tasks
// (servers, consumers, the outbox relay) run until a signal or the first failure, then
// the service shuts down in a fixed order: fail readiness, stop consuming, drain RPCs,
// flush producers, close pools, flush telemetry. Each step is registered by main with
// OnStop, in that order, so the order is visible in one place.
package run

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/h2a26/go/internal/obs"
)

// Lifecycle runs tasks and stops them in order.
type Lifecycle struct {
	ready   atomic.Bool
	mu      sync.Mutex
	tasks   []task
	stops   []step
	checks  []func(context.Context) error
	timeout time.Duration
}

type task struct {
	name string
	fn   func(context.Context) error
}

type step struct {
	name string
	fn   func(context.Context) error
}

// New returns a lifecycle whose shutdown steps share timeout (default 25 s, inside the
// 30 s Kubernetes termination grace).
func New(timeout time.Duration) *Lifecycle {
	if timeout <= 0 {
		timeout = 25 * time.Second
	}
	return &Lifecycle{timeout: timeout}
}

// Go registers a background task. Its context is cancelled after the stop steps ran;
// a task that returns an error before that triggers shutdown.
func (l *Lifecycle) Go(name string, fn func(ctx context.Context) error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.tasks = append(l.tasks, task{name, fn})
}

// OnStop registers a shutdown step; steps run in registration order.
func (l *Lifecycle) OnStop(name string, fn func(ctx context.Context) error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.stops = append(l.stops, step{name, fn})
}

// Ready reports readiness (served on /readyz).
func (l *Lifecycle) Ready() bool { return l.ready.Load() }

// ReadyCheck adds a check that /readyz runs, such as pinging the service's own database:
// readiness fails while a hard dependency is unreachable (conventions §8).
func (l *Lifecycle) ReadyCheck(fn func(ctx context.Context) error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.checks = append(l.checks, fn)
}

// Run starts the tasks, marks the service ready, and blocks until ctx ends, SIGINT or
// SIGTERM arrives, or a task fails; then it shuts down and returns the first task error.
func (l *Lifecycle) Run(ctx context.Context) error {
	sigCtx, stopSignals := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	taskCtx, cancelTasks := context.WithCancel(context.Background())
	defer cancelTasks()

	l.mu.Lock()
	tasks := append([]task(nil), l.tasks...)
	l.mu.Unlock()
	failed := make(chan error, len(tasks))
	var wg sync.WaitGroup
	for _, t := range tasks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := t.fn(taskCtx); err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, http.ErrServerClosed) {
				failed <- fmt.Errorf("%s: %w", t.name, err)
			}
		}()
	}
	l.ready.Store(true)
	slog.InfoContext(ctx, "service ready")

	var runErr error
	select {
	case <-sigCtx.Done():
		slog.InfoContext(ctx, "shutting down", "cause", context.Cause(sigCtx).Error())
	case runErr = <-failed:
		slog.ErrorContext(ctx, "task failed; shutting down", "error", runErr.Error())
	}
	l.ready.Store(false)

	stopCtx, cancel := context.WithTimeout(context.Background(), l.timeout)
	defer cancel()
	l.mu.Lock()
	stops := append([]step(nil), l.stops...)
	l.mu.Unlock()
	for _, s := range stops {
		t0 := time.Now()
		if err := s.fn(stopCtx); err != nil {
			slog.WarnContext(ctx, "shutdown step failed", "step", s.name, "error", err.Error())
			continue
		}
		slog.InfoContext(ctx, "shutdown step done", "step", s.name, "duration_ms", time.Since(t0).Milliseconds())
	}
	cancelTasks()
	wg.Wait()
	return runErr
}

// AdminServer serves /livez (process up) and /readyz (ready for traffic) on addr. It is
// registered as a task and stopped last by its own OnStop step.
func (l *Lifecycle) AdminServer(addr string) (*http.Server, net.Listener, error) {
	mux := http.NewServeMux()
	mux.HandleFunc("PUT /loglevel", obs.LevelHandler)
	mux.HandleFunc("GET /livez", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if !l.Ready() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), time.Second)
		defer cancel()
		l.mu.Lock()
		checks := append([]func(context.Context) error(nil), l.checks...)
		l.mu.Unlock()
		for _, c := range checks {
			if err := c(ctx); err != nil {
				http.Error(w, err.Error(), http.StatusServiceUnavailable)
				return
			}
		}
		w.WriteHeader(http.StatusOK)
	})
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, nil, err
	}
	return &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}, ln, nil
}
