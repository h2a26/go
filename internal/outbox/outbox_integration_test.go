package outbox_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/protobuf/proto"

	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/kafkax"
	"github.com/h2a26/go/internal/kafkax/kafkatest"
	"github.com/h2a26/go/internal/outbox"
	"github.com/h2a26/go/internal/pgdb"
	"github.com/h2a26/go/internal/pgdb/pgtest"
)

const schema = `
CREATE TABLE outbox (
  id uuid PRIMARY KEY, topic text NOT NULL, msg_key bytea NOT NULL, partition int, ce_type text NOT NULL,
  payload bytea NOT NULL, headers jsonb NOT NULL DEFAULT '{}', created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
  published_at timestamptz);
CREATE FUNCTION outbox_notify() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN PERFORM pg_notify('outbox', ''); RETURN NULL; END $$;
CREATE TRIGGER outbox_notify AFTER INSERT ON outbox FOR EACH STATEMENT EXECUTE FUNCTION outbox_notify();`

type got struct {
	key     string
	version uint64
	part    int32
	traceID trace.TraceID
	ceID    string
	ceType  string
	source  string
}

// TestOutboxToKafkaKeepsOrderAndTrace is the ADR-0014 continuity check: events written
// inside a traced request reach a consumer whose span is in the same trace, in order per
// key, with CloudEvents headers, an explicit partition honoured, and a poison record
// sent to the DLQ without stopping the partition.
func TestOutboxToKafkaKeepsOrderAndTrace(t *testing.T) {
	pool := pgtest.Pool(t, fstest.MapFS{"0001.sql": {Data: []byte(schema)}})
	cfg := kafkatest.Config(t)
	topics := kafkatest.Topics(t, "outbox-it", 3, "", ".dlq.it")
	topic, dlqTopic := topics[0], topics[1]
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	tp := sdktrace.NewTracerProvider()
	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.TraceContext{})
	reqCtx, span := tp.Tracer("test").Start(ctx, "CreateTrip")
	want := span.SpanContext().TraceID()

	// 3 keys × 10 versions, one record pinned to partition 2, one poison record.
	var msgs []outbox.Message
	for v := 1; v <= 10; v++ {
		for _, k := range []string{"a", "b", "c"} {
			msgs = append(msgs, outbox.Message{Topic: topic, Key: k, Payload: &tripv1.TripUpdated{TripId: k, Version: uint64(v)}})
		}
	}
	msgs = append(msgs,
		outbox.Message{Topic: topic, Key: "pinned", Partition: new(int32(2)), Payload: &tripv1.TripUpdated{TripId: "pinned"}},
		outbox.Message{Topic: topic, Key: "poison", Payload: &tripv1.TripUpdated{TripId: "poison"}})
	if err := pgdb.InTx(reqCtx, pool, func(tx pgx.Tx) error { return outbox.Write(reqCtx, tx, msgs...) }); err != nil {
		t.Fatal(err)
	}
	span.End()

	producer, err := kafkax.NewProducer(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer producer.Close()
	relay := &outbox.Relay{Pool: pool, Producer: producer, Source: "test", Poll: 100 * time.Millisecond}
	go func() { _ = relay.Run(ctx) }()
	defer func() { _ = relay.Stop(context.Background()) }()

	var mu sync.Mutex
	var seen []got
	done := make(chan struct{})
	handler := func(ctx context.Context, r *kgo.Record) error {
		var m tripv1.TripUpdated
		if err := proto.Unmarshal(r.Value, &m); err != nil {
			return err
		}
		if m.TripId == "poison" {
			return errors.New("cannot handle")
		}
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, got{string(r.Key), m.Version, r.Partition, trace.SpanContextFromContext(ctx).TraceID(),
			kafkax.Header(r, kafkax.HeaderID), kafkax.Header(r, kafkax.HeaderType), kafkax.Header(r, kafkax.HeaderSource)})
		if len(seen) == len(msgs)-1 {
			close(done)
		}
		return nil
	}
	consumer, err := kafkax.NewConsumer(ctx, cfg, kafkax.ConsumerOptions{Group: topic + "-g", Topics: []string{topic}, Name: "it",
		Backoff: 10 * time.Millisecond}, handler)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = consumer.Run(ctx) }()
	defer func() { _ = consumer.Stop(context.Background()) }()

	select {
	case <-done:
	case <-ctx.Done():
		t.Fatalf("got %d of %d records", len(seen), len(msgs)-1)
	}
	mu.Lock()
	defer mu.Unlock()
	last := map[string]uint64{}
	for _, g := range seen {
		if g.traceID != want {
			t.Fatalf("record %s/%d in trace %s, want %s", g.key, g.version, g.traceID, want)
		}
		if g.ceID == "" || g.ceType != "rh.trip.v1.TripUpdated" || g.source != "test" {
			t.Fatalf("CloudEvents headers %+v", g)
		}
		if g.key == "pinned" && g.part != 2 {
			t.Fatalf("pinned record on partition %d", g.part)
		}
		if g.key != "pinned" && g.version != last[g.key]+1 {
			t.Fatalf("key %s: version %d after %d", g.key, g.version, last[g.key])
		}
		last[g.key] = g.version
	}

	// The poison record is in the DLQ with the failure and its origin.
	dlq, err := kgo.NewClient(kgo.SeedBrokers(cfg.Brokers...), kgo.ConsumeTopics(dlqTopic))
	if err != nil {
		t.Fatal(err)
	}
	defer dlq.Close()
	fs := dlq.PollRecords(ctx, 1)
	if errs := fs.Errors(); len(errs) > 0 || fs.NumRecords() != 1 {
		t.Fatalf("DLQ: %v %d", errs, fs.NumRecords())
	}
	r := fs.Records()[0]
	if string(r.Key) != "poison" || kafkax.Header(r, "dlq_topic") != topic || kafkax.Header(r, "dlq_error") != "cannot handle" {
		t.Fatalf("DLQ record %s %v", r.Key, r.Headers)
	}

	var unpublished int
	_ = pool.QueryRow(ctx, "SELECT count(*) FROM outbox WHERE published_at IS NULL").Scan(&unpublished)
	if unpublished != 0 {
		t.Fatalf("%d rows unpublished", unpublished)
	}
	t.Logf("%d records, all in trace %s", len(seen), want)
}

// The leader deletes what is only kept against repeats, in the tables a service has.
func TestOldRowsAreDeleted(t *testing.T) {
	pool := pgtest.Pool(t, fstest.MapFS{"0001.sql": {Data: []byte(schema + `
		CREATE TABLE processed_events (consumer text, event_id int, processed_at timestamptz NOT NULL);
		INSERT INTO processed_events SELECT 'c', g, now() - interval '31 days' FROM generate_series(1, 12000) g;
		INSERT INTO processed_events VALUES ('c', 0, now() - interval '29 days');
		INSERT INTO outbox (id, topic, msg_key, ce_type, payload, published_at) VALUES
			(gen_random_uuid(), 't', '', 'x', '', now() - interval '4 days'),
			(gen_random_uuid(), 't', '', 'x', '', now() - interval '2 days');`)}})
	producer, err := kgo.NewClient(kgo.SeedBrokers(kafkatest.Config(t).Brokers...))
	if err != nil {
		t.Fatal(err)
	}
	defer producer.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	relay := &outbox.Relay{Pool: pool, Producer: producer, Source: "it"}
	go func() { _ = relay.Run(ctx) }()
	left := func(table string) (n int) {
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM "+table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for left("processed_events") != 1 || left("outbox") != 1 {
		if ctx.Err() != nil {
			t.Fatalf("%d marks and %d events left", left("processed_events"), left("outbox"))
		}
		time.Sleep(50 * time.Millisecond)
	}
}
