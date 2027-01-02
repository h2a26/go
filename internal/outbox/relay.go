package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"

	"github.com/h2a26/go/internal/kafkax"
	"github.com/h2a26/go/internal/obs"
)

// Relay publishes unpublished outbox rows in created_at order. One pod per service
// leads, holding a session advisory lock keyed by the service's schema; the others wait
// as standbys and take over within a poll interval when the leader's session ends.
type Relay struct {
	Pool     *pgxpool.Pool
	Producer *kgo.Client
	// Source is the CloudEvents source, the service name.
	Source string
	// Batch is the most rows per round (default 500).
	Batch int
	// Poll is the safety-net interval when no NOTIFY arrives (default 500 ms).
	Poll time.Duration
	// Retention is how long published rows are kept for debugging (default 72 h).
	Retention time.Duration

	once    sync.Once
	stopCtx context.Context
	stop    context.CancelFunc
	done    chan struct{}
}

func (r *Relay) init() {
	r.once.Do(func() {
		r.stopCtx, r.stop = context.WithCancel(context.Background())
		r.done = make(chan struct{})
	})
}

// Stop ends Run after a last round, so rows written by the RPCs drained just before
// are published by this pod rather than waiting for the next leader (shutdown step
// "flush producers").
func (r *Relay) Stop(ctx context.Context) error {
	r.init()
	r.stop()
	select {
	case <-r.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Run relays until Stop or ctx ends.
func (r *Relay) Run(ctx context.Context) error {
	r.init()
	defer close(r.done)
	cancel := context.AfterFunc(ctx, r.stop)
	defer cancel()
	ctx = r.stopCtx
	if r.Batch <= 0 {
		r.Batch = 500
	}
	if r.Poll <= 0 {
		r.Poll = 500 * time.Millisecond
	}
	if r.Retention <= 0 {
		r.Retention = 72 * time.Hour
	}
	age, _ := otel.Meter("github.com/h2a26/go/internal/outbox").Float64Gauge("rh_outbox_oldest_unpublished_seconds",
		metric.WithUnit("s"), metric.WithDescription("Age of the oldest unpublished outbox row (leader only)"))
	for {
		err := r.lead(ctx, age)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			slog.WarnContext(ctx, "outbox relay stopped leading", "source", r.Source, obs.Err(err))
		}
		select {
		case <-time.After(r.Poll):
		case <-ctx.Done():
			return nil
		}
	}
}

// lead takes the lock on a dedicated connection and relays while it holds it. Closing
// that connection releases the lock and the LISTEN.
func (r *Relay) lead(ctx context.Context, age metric.Float64Gauge) error {
	conn, err := pgx.ConnectConfig(ctx, r.Pool.Config().ConnConfig.Copy())
	if err != nil {
		return err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	var leader bool
	if err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock(hashtext(current_schema() || ':outbox_relay'))").Scan(&leader); err != nil {
		return err
	}
	if !leader {
		return nil
	}
	if _, err := conn.Exec(ctx, "LISTEN outbox"); err != nil {
		return err
	}
	slog.InfoContext(ctx, "outbox relay leading", "source", r.Source)
	var pruned time.Time
	for {
		n, oldest, err := r.round(ctx)
		if err != nil {
			return err
		}
		age.Record(ctx, oldest.Seconds())
		if n == r.Batch {
			continue // more waiting
		}
		if time.Since(pruned) > time.Hour {
			if err := r.prune(ctx); err != nil && ctx.Err() == nil {
				slog.WarnContext(ctx, "old rows not deleted; tried again in an hour", obs.Err(err))
			}
			pruned = time.Now()
		}
		wctx, cancel := context.WithTimeout(ctx, r.Poll)
		_, err = conn.WaitForNotification(wctx)
		cancel()
		if ctx.Err() != nil {
			last, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_, _, err := r.round(last)
			return err
		}
		if err != nil && !errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("wait for notification: %w", err)
		}
	}
}

// marksRetention is how long a service remembers the events and requests it has handled:
// longer than any topic keeps an event that could come again, or an app repeats a request.
const marksRetention = 30 * 24 * time.Hour

// prune deletes old rows of the tables conventions §4 gives every service that needs them.
// The leader does it, so there is one place and one replica for all three.
func (r *Relay) prune(ctx context.Context) error {
	const batch = 10_000
	for _, t := range []struct {
		table, column string
		keep          time.Duration
	}{
		{"outbox", "published_at", r.Retention},
		{"processed_events", "processed_at", marksRetention},
		{"idempotency_keys", "created_at", marksRetention},
	} {
		var exists bool
		if err := r.Pool.QueryRow(ctx, "SELECT to_regclass($1) IS NOT NULL", t.table).Scan(&exists); err != nil {
			return err
		}
		for exists {
			tag, err := r.Pool.Exec(ctx, fmt.Sprintf(`DELETE FROM %[1]s WHERE ctid = ANY(ARRAY(
				SELECT ctid FROM %[1]s WHERE %[2]s < now() - $1::interval LIMIT %[3]d))`, t.table, t.column, batch),
				fmt.Sprintf("%d seconds", int(t.keep.Seconds())))
			if err != nil {
				return fmt.Errorf("prune %s: %w", t.table, err)
			}
			if tag.RowsAffected() < batch {
				break
			}
		}
	}
	return nil
}

type row struct {
	id        uuid.UUID
	topic     string
	key       []byte
	partition *int32
	ceType    string
	payload   []byte
	headers   []byte
	createdAt time.Time
}

// round publishes one batch and marks the rows published up to the first failure, so
// a failed row and everything after it are retried in order next round. Rows already
// sent after a failure are sent again then: delivery is at least once.
func (r *Relay) round(ctx context.Context) (int, time.Duration, error) {
	rows, err := r.Pool.Query(ctx, `SELECT id, topic, msg_key, partition, ce_type, payload, headers, created_at
		FROM outbox WHERE published_at IS NULL ORDER BY created_at, id LIMIT $1`, r.Batch)
	if err != nil {
		return 0, 0, err
	}
	var batch []row
	var x row
	if _, err := pgx.ForEachRow(rows, []any{&x.id, &x.topic, &x.key, &x.partition, &x.ceType, &x.payload, &x.headers, &x.createdAt},
		func() error { batch = append(batch, x); return nil }); err != nil {
		return 0, 0, err
	}
	if len(batch) == 0 {
		return 0, 0, nil
	}
	oldest := time.Since(batch[0].createdAt)

	recs := make([]*kgo.Record, len(batch))
	spans := make([]trace.Span, len(batch))
	tracer := otel.Tracer("github.com/h2a26/go/internal/outbox")
	for i, b := range batch {
		rec := &kgo.Record{Topic: b.topic, Key: b.key, Value: b.payload, Partition: kafkax.AutoPartition}
		if b.partition != nil {
			rec.Partition = *b.partition
		}
		kafkax.SetCloudEvent(rec, b.id.String(), b.ceType, r.Source, b.createdAt)
		// Continue the writer's trace: a producer span whose context goes in the headers.
		carrier := propagation.MapCarrier{}
		_ = json.Unmarshal(b.headers, &carrier)
		pctx := otel.GetTextMapPropagator().Extract(ctx, carrier)
		pctx, spans[i] = tracer.Start(pctx, "send "+b.topic, trace.WithSpanKind(trace.SpanKindProducer),
			trace.WithAttributes(semconv.MessagingSystemNameKafka, semconv.MessagingOperationTypeSend,
				semconv.MessagingDestinationName(b.topic), semconv.MessagingMessageID(b.id.String())))
		kafkax.Inject(pctx, rec)
		recs[i] = rec
	}
	// Results come back in completion order; match them to rows by record.
	failed := map[*kgo.Record]error{}
	for _, pr := range r.Producer.ProduceSync(ctx, recs...) {
		if pr.Err != nil {
			failed[pr.Record] = pr.Err
		}
	}
	var sent []uuid.UUID
	var first error
	for i, rec := range recs {
		if err := failed[rec]; err != nil {
			spans[i].RecordError(err)
			spans[i].SetStatus(codes.Error, err.Error())
			if first == nil {
				first = err
			}
		} else if first == nil {
			sent = append(sent, batch[i].id)
		}
		spans[i].End()
	}
	if len(sent) > 0 {
		if _, err := r.Pool.Exec(ctx, "UPDATE outbox SET published_at = now() WHERE id = ANY($1)", sent); err != nil {
			return 0, oldest, err
		}
	}
	if first != nil {
		return len(sent), oldest, fmt.Errorf("produce: %w", first)
	}
	return len(batch), oldest, nil
}
