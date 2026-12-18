package store

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/h2a26/go/services/payments/internal/psp"
	"github.com/h2a26/go/services/payments/internal/rails"
)

// Instruction kinds, directions and states (TSD §5.13, PAY-BR-24).
const (
	InsCapture = "CAPTURE"
	InsMIT     = "MIT_CHARGE"
	InsRefund  = "REFUND"
	// InsCollection is a payment the payer made on the provider's hosted page (E4a).
	InsCollection = "COLLECTION"
	// InsChargeback is money the provider took for a dispute (its fee rides on the
	// same settlement line); InsChargebackReversal gives the amount back when it is won (E4b).
	InsChargeback         = "CHARGEBACK"
	InsChargebackReversal = "CHARGEBACK_REVERSAL"
	DirIn                 = "IN"
	DirOut                = "OUT"
	InsSubmitted          = "SUBMITTED"
	InsAccepted           = "ACCEPTED"
	InsSettled            = "SETTLED"
	InsFailed             = "FAILED"
)

// Instruction is one money call to a rail.
type Instruction struct {
	ID, Kind, Direction, Rail, PartyType, PartyID string
	Amount                                        int64
	Key, SourceType, SourceID, LedgerRef          string
	State, ProviderRef, FailureCode               string
	AcceptedAt                                    time.Time
	BatchID, ValueDate                            string
	CreatedAt                                     time.Time
}

// PSPClearing is the ledger account a rail's payments sit in until settled.
func PSPClearing(rail string) string { return "psp_clearing:" + rail }

// SubmitInstruction records an instruction SUBMITTED before its call; a retry with the
// same key finds the first.
func SubmitInstruction(ctx context.Context, q Q, in Instruction, now time.Time) error {
	_, err := q.Exec(ctx, `INSERT INTO payment_instructions (id, kind, direction, rail, party_type, party_id, amount_minor,
		idempotency_key, source_type, source_id, ledger_ref, state, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, 'SUBMITTED', $12, $12) ON CONFLICT (idempotency_key) DO NOTHING`,
		uuid.Must(uuid.NewV7()), in.Kind, in.Direction, in.Rail, in.PartyType, in.PartyID, in.Amount, in.Key, in.SourceType,
		in.SourceID, in.LedgerRef, now)
	return err
}

// FinishInstruction applies the rail's definite answer to a SUBMITTED instruction: ACCEPTED
// with its reference, recording the journal the ledger should post, or FAILED.
func FinishInstruction(ctx context.Context, q Q, key string, res psp.Result, now time.Time) error {
	if !res.OK {
		_, err := q.Exec(ctx, `UPDATE payment_instructions SET state = 'FAILED', failure_code = $2, updated_at = $3
			WHERE idempotency_key = $1 AND state = 'SUBMITTED'`, key, res.Code, now)
		return err
	}
	var rail, dir, ref string
	var amount int64
	err := q.QueryRow(ctx, `UPDATE payment_instructions SET state = 'ACCEPTED', provider_ref = $2, accepted_at = $3, updated_at = $3
		WHERE idempotency_key = $1 AND state = 'SUBMITTED' RETURNING rail, direction, ledger_ref, amount_minor`,
		key, res.Ref, now).Scan(&rail, &dir, &ref, &amount)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	debit, credit := amount, int64(0)
	if dir == DirOut {
		debit, credit = 0, amount
	}
	return Expect(ctx, q, ref, PSPClearing(rail), debit, credit, rail, rails.Day(now), now)
}

// Expect records a journal payments expects the ledger to post, checked by reconciliation.
func Expect(ctx context.Context, q Q, ref, account string, debit, credit int64, rail, day string, now time.Time) error {
	_, err := q.Exec(ctx, `INSERT INTO ledger_expectations (external_ref, account, debit_minor, credit_minor, rail, subject_date, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7) ON CONFLICT (external_ref) DO NOTHING`, ref, account, debit, credit, rail, day, now)
	return err
}

const instructionCols = `id::text, kind, direction, rail, party_type, party_id::text, amount_minor, idempotency_key,
	source_type, source_id::text, ledger_ref, state, coalesce(provider_ref, ''), coalesce(failure_code, ''),
	coalesce(accepted_at, 'epoch'), coalesce(batch_id, ''), coalesce(value_date::text, ''), created_at`

// Instructions lists instructions, newest first, by state and source when given.
func Instructions(ctx context.Context, q Q, state, sourceID string, limit int) ([]Instruction, error) {
	var src any
	if sourceID != "" {
		if _, err := uuid.Parse(sourceID); err != nil {
			return nil, nil //nolint:nilerr // not an ID, so nothing has it as its source
		}
		src = sourceID
	}
	rows, err := q.Query(ctx, `SELECT `+instructionCols+` FROM payment_instructions
		WHERE ($1 = '' OR state = $1) AND ($2::uuid IS NULL OR source_id = $2::uuid)
		ORDER BY created_at DESC, id DESC LIMIT $3`, state, src, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Instruction])
}
