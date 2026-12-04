package router

import (
	"context"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace"

	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
)

// Batcher sends deliveries to gateway pods: one queue and one RPC in flight per pod, so a
// user's frames reach the pod in the order they were routed, and up to MaxBatch frames
// waiting at most Linger share one RPC (gateway TSD §4.2).
type Batcher struct {
	Gateways Gateways
	Linger   time.Duration // default 5 ms
	MaxBatch int           // default 256
	Timeout  time.Duration // per RPC, default 1 s
	Idle     time.Duration // a pod's worker exits after this without traffic, default 1 min

	mu     sync.Mutex
	queues map[string]*podQueue
	wg     sync.WaitGroup
	closed bool
}

// QueueSize bounds the frames waiting per pod; beyond it a frame counts as not delivered and
// the app gets it from the inbox or Sync().
const QueueSize = 4096

type item struct {
	ctx  context.Context
	d    *devicev1.Delivery
	done func(delivered bool)
}

type podQueue struct{ ch chan item }

func (b *Batcher) defaults() {
	if b.Linger <= 0 {
		b.Linger = 5 * time.Millisecond
	}
	if b.MaxBatch <= 0 {
		b.MaxBatch = 256
	}
	if b.Timeout <= 0 {
		b.Timeout = time.Second
	}
	if b.Idle <= 0 {
		b.Idle = time.Minute
	}
}

// Send queues d for pod; done runs once with the outcome, on its own goroutine.
func (b *Batcher) Send(ctx context.Context, pod string, d *devicev1.Delivery, done func(delivered bool)) {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		go done(false)
		return
	}
	if b.queues == nil {
		b.defaults()
		b.queues = map[string]*podQueue{}
	}
	q := b.queues[pod]
	if q == nil {
		q = &podQueue{ch: make(chan item, QueueSize)}
		b.queues[pod] = q
		b.wg.Add(1)
		go b.work(pod, q)
	}
	select {
	case q.ch <- item{ctx: ctx, d: d, done: done}:
		b.mu.Unlock()
	default:
		b.mu.Unlock()
		go done(false)
	}
}

func (b *Batcher) work(pod string, q *podQueue) {
	defer b.wg.Done()
	idle := time.NewTimer(b.Idle)
	defer idle.Stop()
	for {
		var first item
		select {
		case it, ok := <-q.ch:
			if !ok {
				return
			}
			first = it
		case <-idle.C:
			b.mu.Lock()
			if len(q.ch) == 0 && !b.closed {
				delete(b.queues, pod)
				b.mu.Unlock()
				return
			}
			b.mu.Unlock()
			idle.Reset(b.Idle)
			continue
		}
		batch := []item{first}
		linger := time.NewTimer(b.Linger)
	fill:
		for len(batch) < b.MaxBatch {
			select {
			case it, ok := <-q.ch:
				if !ok {
					break fill
				}
				batch = append(batch, it)
			case <-linger.C:
				break fill
			}
		}
		linger.Stop()
		b.flush(pod, batch)
		idle.Reset(b.Idle)
	}
}

var tracer = otel.Tracer("github.com/h2a26/go/services/push-router")

func (b *Batcher) flush(pod string, batch []item) {
	links := make([]trace.Link, 0, len(batch))
	ds := make([]*devicev1.Delivery, len(batch))
	for i, it := range batch {
		ds[i] = it.d
		if sc := trace.SpanContextFromContext(it.ctx); sc.IsValid() {
			links = append(links, trace.Link{SpanContext: sc})
		}
	}
	// One batch serves many traces: a single message keeps its own trace, a larger batch gets
	// a root span linked to each message's.
	ctx := context.Background()
	opts := []trace.SpanStartOption{trace.WithSpanKind(trace.SpanKindInternal)}
	if len(batch) == 1 {
		ctx = context.WithoutCancel(batch[0].ctx)
	} else {
		opts = append(opts, trace.WithLinks(links...), trace.WithNewRoot())
	}
	ctx, span := tracer.Start(ctx, "push-router deliver", opts...)
	ctx, cancel := context.WithTimeout(ctx, b.Timeout)
	ok, err := b.Gateways.Deliver(ctx, pod, ds)
	cancel()
	if err != nil {
		span.RecordError(err)
	}
	span.End()
	for i, it := range batch {
		delivered := err == nil && i < len(ok) && ok[i]
		go it.done(delivered)
	}
}

// Close stops taking deliveries and waits until the queued ones are sent or ctx ends.
func (b *Batcher) Close(ctx context.Context) error {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil
	}
	b.closed = true
	for _, q := range b.queues {
		close(q.ch)
	}
	b.mu.Unlock()
	done := make(chan struct{})
	go func() { b.wg.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
