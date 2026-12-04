// Package outbox is the transactional outbox (conventions §4, ADR-0003): a state change
// and the events it causes commit in one transaction, and a relay publishes them to
// Kafka afterwards. The trace context of the writing request is stored with each row
// and continued by the relay, so a consumer's span joins the same trace (ADR-0014 D3).
package outbox

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"google.golang.org/protobuf/proto"
)

// Message is one event to publish.
type Message struct {
	Topic string
	// Key orders the topic: events with one key are published in the order written.
	Key string
	// Partition, when set, overrides key hashing (dispatch regions).
	Partition *int32
	// Type is the CloudEvents type, the payload's full protobuf name.
	Type    string
	Payload proto.Message
}

// Partition returns p as a Message.Partition.
func Partition(p int32) *int32 { return &p }

// Write inserts msgs in tx. The caller commits the transaction with the state change.
// created_at is clock_timestamp(), not now(): two transactions that change the same row
// are serialised by its lock, so the later one's rows always sort after the earlier's
// even when it began first.
func Write(ctx context.Context, tx pgx.Tx, msgs ...Message) error {
	hdr := propagation.MapCarrier{}
	otel.GetTextMapPropagator().Inject(ctx, hdr)
	headers, err := json.Marshal(hdr)
	if err != nil {
		return err
	}
	b := &pgx.Batch{}
	for _, m := range msgs {
		if m.Topic == "" || m.Payload == nil {
			return fmt.Errorf("outbox: message needs Topic and Payload")
		}
		typ := m.Type
		if typ == "" {
			typ = string(m.Payload.ProtoReflect().Descriptor().FullName())
		}
		payload, err := proto.Marshal(m.Payload)
		if err != nil {
			return fmt.Errorf("outbox: marshal %s: %w", typ, err)
		}
		id, err := uuid.NewV7()
		if err != nil {
			return err
		}
		b.Queue(`INSERT INTO outbox (id, topic, msg_key, partition, ce_type, payload, headers, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, clock_timestamp())`,
			id, m.Topic, []byte(m.Key), m.Partition, typ, payload, headers)
	}
	return tx.SendBatch(ctx, b).Close()
}
