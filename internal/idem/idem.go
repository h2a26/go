// Package idem makes retried requests and redelivered events safe (conventions §4):
// a mutating RPC stores its response under the caller's request_id in the same
// transaction as its effect, and a consumer records each event it has applied.
package idem

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"

	"github.com/h2a26/go/internal/apperr"
)

// Hash is the request fingerprint: a retry must send the same request.
func Hash(m proto.Message) []byte {
	b, _ := proto.MarshalOptions{Deterministic: true}.Marshal(m)
	h := sha256.Sum256(b)
	return h[:]
}

// Begin claims (scope, key) in tx. When an earlier call already committed under that
// key, Begin returns its response with done true; the caller returns it and changes
// nothing. A concurrent call with the same key waits on the first one's row until it
// commits or rolls back, so exactly one of them does the work. Reusing a key for a
// different request is an error (IDEMPOTENCY_KEY_REUSED).
func Begin(ctx context.Context, tx pgx.Tx, scope, key string, requestHash []byte) (response []byte, done bool, err error) {
	if key == "" {
		return nil, false, apperr.New(apperr.Invalid, "REQUEST_ID_REQUIRED", "request_id is required")
	}
	tag, err := tx.Exec(ctx, `INSERT INTO idempotency_keys (scope, key, request_hash, status)
		VALUES ($1, $2, $3, 'IN_PROGRESS') ON CONFLICT DO NOTHING`, scope, key, requestHash)
	if err != nil {
		return nil, false, err
	}
	if tag.RowsAffected() == 1 {
		return nil, false, nil
	}
	var hash []byte
	if err := tx.QueryRow(ctx, "SELECT request_hash, response FROM idempotency_keys WHERE scope = $1 AND key = $2",
		scope, key).Scan(&hash, &response); err != nil {
		return nil, false, err
	}
	if !bytes.Equal(hash, requestHash) {
		return nil, false, apperr.New(apperr.Invalid, "IDEMPOTENCY_KEY_REUSED", "request_id was used for a different request")
	}
	return response, true, nil
}

// Finish stores the response for (scope, key) in the same transaction as the effect.
func Finish(ctx context.Context, tx pgx.Tx, scope, key string, response []byte) error {
	tag, err := tx.Exec(ctx, `UPDATE idempotency_keys SET response = $3, status = 'DONE'
		WHERE scope = $1 AND key = $2 AND status = 'IN_PROGRESS'`, scope, key, response)
	if err == nil && tag.RowsAffected() != 1 {
		err = errors.New("idem: Finish without Begin")
	}
	return err
}

// FirstDelivery records that consumer applied eventID and reports whether this is the
// first time. Call it in the transaction that applies the event; on false, skip it.
func FirstDelivery(ctx context.Context, tx pgx.Tx, consumer, eventID string) (bool, error) {
	tag, err := tx.Exec(ctx, `INSERT INTO processed_events (consumer, event_id) VALUES ($1, $2)
		ON CONFLICT DO NOTHING`, consumer, eventID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// Querier is a pool, a connection or a transaction.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Done returns the response of a request already finished under (scope, key) with the
// same hash, outside any transaction. A use case that calls another service before its
// transaction checks Done first, so a retry returns the earlier result without calling
// again; a key in progress, unknown or reused for another request is left to Begin.
func Done(ctx context.Context, q Querier, scope, key string, requestHash []byte) ([]byte, bool, error) {
	var hash, resp []byte
	err := q.QueryRow(ctx, `SELECT request_hash, response FROM idempotency_keys
		WHERE scope = $1 AND key = $2 AND status = 'DONE'`, scope, key).Scan(&hash, &resp)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil || !bytes.Equal(hash, requestHash) {
		return nil, false, err
	}
	return resp, true, nil
}
