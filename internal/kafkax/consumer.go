package kafkax

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.opentelemetry.io/otel/trace"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/obs"
)

// Handler handles one record. Returning nil means its effect is durable, so the offset
// may be committed. Kafka delivers at least once, so a handler must be idempotent
// (version checks or processed_events, conventions §6).
type Handler func(ctx context.Context, r *kgo.Record) error

// ConsumerOptions configure NewConsumer.
type ConsumerOptions struct {
	// Group is the consumer group, "<service>-<purpose>".
	Group  string
	Topics []string
	// Name identifies the consumer in logs and in its DLQ topic `<topic>.dlq.<Name>`.
	Name string
	// Attempts per record before it goes to the DLQ (default 3). An error of kind
	// apperr.Invalid (an undecodable record) goes to the DLQ at once.
	Attempts int
	// Backoff is the first retry delay, doubled per attempt (default 200 ms).
	Backoff time.Duration
	// Quiet logs handled records at DEBUG instead of INFO, for high-rate topics such as
	// driver pings (17.5k/s at peak); failures are logged at ERROR either way.
	Quiet bool
	// CoPartitioned assigns partitions with the range balancer, so with topics of equal
	// partition counts an instance owns partition p of every topic (a join of two topics
	// keyed alike, e.g. trust-safety's ride check, TSD §13.6).
	CoPartitioned bool
	// OnAssigned runs when the group hands this instance partitions, before their records,
	// e.g. to load state for them.
	OnAssigned func(ctx context.Context, assigned map[string][]int32)
}

// Consumer runs a consumer-group loop: poll, handle each partition's records in order
// (partitions in parallel), commit the handled offsets, then allow a rebalance. Offsets
// are never committed past a record whose effect is not durable.
type Consumer struct {
	cl, dlq    *kgo.Client
	o          ConsumerOptions
	h          Handler
	tracer     trace.Tracer
	duration   metric.Float64Histogram
	pollCtx    context.Context
	cancelPoll context.CancelFunc
	done       chan struct{}
}

// NewConsumer joins o.Group on o.Topics. The DLQ producer is created with the same Config.
func NewConsumer(ctx context.Context, c Config, o ConsumerOptions, h Handler, extra ...kgo.Opt) (*Consumer, error) {
	if o.Group == "" || o.Name == "" || len(o.Topics) == 0 {
		return nil, fmt.Errorf("kafkax: consumer needs Group, Name and Topics")
	}
	if o.Attempts <= 0 {
		o.Attempts = 3
	}
	if o.Backoff <= 0 {
		o.Backoff = 200 * time.Millisecond
	}
	opts, err := c.Opts(ctx)
	if err != nil {
		return nil, err
	}
	opts = append(opts,
		kgo.ConsumerGroup(o.Group),
		kgo.ConsumeTopics(o.Topics...),
		kgo.DisableAutoCommit(),
		kgo.BlockRebalanceOnPoll(),
		kgo.FetchMaxWait(500*time.Millisecond),
	)
	if o.CoPartitioned {
		opts = append(opts, kgo.Balancers(kgo.RangeBalancer()))
	}
	if o.OnAssigned != nil {
		opts = append(opts, kgo.OnPartitionsAssigned(func(ctx context.Context, _ *kgo.Client, m map[string][]int32) {
			o.OnAssigned(ctx, m)
		}))
	}
	cl, err := kgo.NewClient(append(opts, extra...)...)
	if err != nil {
		return nil, err
	}
	dlq, err := NewProducer(ctx, c)
	if err != nil {
		cl.Close()
		return nil, err
	}
	hist, _ := otel.Meter("github.com/h2a26/go/internal/kafkax").Float64Histogram("messaging.process.duration",
		metric.WithUnit("s"), metric.WithDescription("Time to handle one record, retries included"))
	pollCtx, cancel := context.WithCancel(context.Background())
	return &Consumer{
		cl: cl, dlq: dlq, o: o, h: h, duration: hist,
		tracer:  otel.Tracer("github.com/h2a26/go/internal/kafkax"),
		pollCtx: pollCtx, cancelPoll: cancel, done: make(chan struct{}),
	}, nil
}

// Run consumes until Stop or ctx ends. Handlers get ctx, so they finish the batch in
// hand after Stop and are cut off only when ctx itself is cancelled. Run returns an
// error only when a record could neither be handled nor sent to the DLQ; the service
// then exits and the record is redelivered after restart.
func (c *Consumer) Run(ctx context.Context) (err error) {
	defer close(c.done)
	defer c.dlq.Close()
	defer c.cl.Close() // leaves the group, so partitions move at once
	stop := context.AfterFunc(ctx, c.cancelPoll)
	defer stop()
	for {
		fs := c.cl.PollFetches(c.pollCtx)
		if c.pollCtx.Err() != nil || fs.IsClientClosed() {
			// A poll blocks rebalances until AllowRebalance; Close would wait on it forever.
			c.cl.AllowRebalance()
			return nil
		}
		fs.EachError(func(t string, p int32, err error) {
			slog.WarnContext(ctx, "kafka fetch failed", "topic", t, "partition", p, obs.Err(err))
		})
		var (
			mu    sync.Mutex
			last  []*kgo.Record
			fatal error
			wg    sync.WaitGroup
		)
		fs.EachPartition(func(p kgo.FetchTopicPartition) {
			if len(p.Records) == 0 {
				return
			}
			wg.Go(func() {
				var done *kgo.Record
				for _, r := range p.Records {
					if err := c.handle(ctx, r); err != nil {
						mu.Lock()
						fatal = errors.Join(fatal, err)
						mu.Unlock()
						break
					}
					done = r
				}
				if done != nil {
					mu.Lock()
					last = append(last, done)
					mu.Unlock()
				}
			})
		})
		wg.Wait()
		if len(last) > 0 {
			// Commit with a fresh deadline: after Stop, ctx is still live but pollCtx is not.
			cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			cerr := c.cl.CommitRecords(cctx, last...)
			cancel()
			if cerr != nil {
				// Not fatal: the records are redelivered and the handlers are idempotent.
				slog.WarnContext(ctx, "kafka commit failed", "consumer", c.o.Name, obs.Err(cerr))
			}
		}
		c.cl.AllowRebalance()
		if fatal != nil {
			return fatal
		}
	}
}

// Stop stops polling and waits for the batch in hand to be handled and committed
// (shutdown step "stop consuming").
func (c *Consumer) Stop(ctx context.Context) error {
	c.cancelPoll()
	select {
	case <-c.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// handle runs the handler with retries, continuing the producer's trace. It returns an
// error only if the record failed and could not be sent to the DLQ, or ctx ended.
func (c *Consumer) handle(ctx context.Context, r *kgo.Record) error {
	ctx = Extract(ctx, r)
	ctx, span := c.tracer.Start(ctx, "process "+r.Topic, trace.WithSpanKind(trace.SpanKindConsumer),
		trace.WithAttributes(semconv.MessagingSystemKafka, semconv.MessagingOperationTypeProcess,
			semconv.MessagingDestinationName(r.Topic), semconv.MessagingConsumerGroupName(c.o.Group),
			semconv.MessagingDestinationPartitionID(strconv.Itoa(int(r.Partition))),
			semconv.MessagingKafkaOffset(int(r.Offset)), semconv.MessagingMessageID(Header(r, HeaderID)),
			attribute.String("cloudevents.event_type", Header(r, HeaderType))))
	defer span.End()

	t0 := time.Now()
	var err error
	attempts := 0
	for backoff := c.o.Backoff; ; backoff *= 2 {
		attempts++
		if err = checkSource(r); err == nil {
			err = c.h(ctx, r)
		}
		if err == nil || attempts >= c.o.Attempts || apperr.KindOf(err) == apperr.Invalid || ctx.Err() != nil {
			break
		}
		select {
		case <-time.After(backoff):
		case <-ctx.Done():
		}
	}
	outcome := "ok"
	switch {
	case err == nil:
	case ctx.Err() != nil:
		outcome = "cancelled"
	default:
		outcome = "dlq"
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		if derr := c.toDLQ(ctx, r, err); derr != nil {
			outcome = "failed"
			err = fmt.Errorf("kafkax: %s/%d@%d: %w (DLQ: %w)", r.Topic, r.Partition, r.Offset, err, derr)
		}
	}
	d := time.Since(t0)
	c.duration.Record(ctx, d.Seconds(), metric.WithAttributes(
		attribute.String("messaging.destination.name", r.Topic), attribute.String("consumer", c.o.Name),
		attribute.String("outcome", outcome)))

	attrs := []slog.Attr{slog.String("consumer", c.o.Name), slog.String("topic", r.Topic),
		slog.Int("partition", int(r.Partition)), slog.Int64("offset", r.Offset),
		slog.String("ce_type", Header(r, HeaderType)), slog.String("ce_id", Header(r, HeaderID)),
		slog.String("outcome", outcome), slog.Int("attempts", attempts), obs.Duration("duration_ms", d)}
	level := slog.LevelInfo
	if c.o.Quiet {
		level = slog.LevelDebug
	}
	if outcome == "dlq" || outcome == "failed" {
		level = slog.LevelError
		attrs = append(attrs, obs.Err(err))
	}
	slog.LogAttrs(ctx, level, "event handled", attrs...)
	switch outcome {
	case "ok", "dlq":
		return nil
	case "cancelled":
		return ctx.Err()
	}
	return err
}

// toDLQ copies r to `<topic>.dlq.<consumer>` with the failure and the original position.
func (c *Consumer) toDLQ(ctx context.Context, r *kgo.Record, cause error) error {
	d := &kgo.Record{Topic: r.Topic + ".dlq." + c.o.Name, Key: r.Key, Value: r.Value, Partition: AutoPartition,
		Headers: append([]kgo.RecordHeader(nil), r.Headers...)}
	SetHeader(d, "dlq_error", cause.Error())
	SetHeader(d, "dlq_topic", r.Topic)
	SetHeader(d, "dlq_partition", strconv.Itoa(int(r.Partition)))
	SetHeader(d, "dlq_offset", strconv.FormatInt(r.Offset, 10))
	SetHeader(d, "dlq_consumer", c.o.Name)
	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return c.dlq.ProduceSync(pctx, d).FirstErr()
}

var producers atomic.Pointer[map[string][]string]

// UseProducers sets, for every consumer in the process, which CloudEvents sources each
// topic accepts (threat model TM-22, internal/rpcpolicy.EventProducers). A record from
// another source, or on a topic that is not listed, goes to the DLQ unapplied. Without
// it (tests) every source is accepted.
func UseProducers(m map[string][]string) { producers.Store(&m) }

// ReasonSourceNotAllowed marks a dead-lettered event from an unexpected producer.
const ReasonSourceNotAllowed = "EVENT_SOURCE_NOT_ALLOWED"

func checkSource(r *kgo.Record) error {
	p := producers.Load()
	if p == nil {
		return nil
	}
	src := Header(r, HeaderSource)
	if !slices.Contains((*p)[r.Topic], src) {
		return apperr.New(apperr.Invalid, ReasonSourceNotAllowed, fmt.Sprintf("%s does not accept events from %q", r.Topic, src))
	}
	return nil
}
