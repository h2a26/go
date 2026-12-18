// Package sim is the simulated rails (ADR-0021 D3), local only: the stand-in PSP's side of
// settlement and a stand-in bank. They keep their own records in tables of their own, so a
// settlement survives restarts, and they are read by payments only through the rails
// ports, as a vendor would be.
//
//   - Every payment and refund the stand-in PSP makes is recorded (RecordOp).
//   - After midnight (MYT) it cuts a batch of the previous day's operations: gross, a fee of
//     FeeBps on payments (none on refunds) and net, with a value date one business day
//     later; the batch's net is paid into the bank's operating account on that date, the
//     batch ID as the transfer's reference.
//   - The bank serves a day's statement once the day has started.
//   - A payout rail (payouts.go) pays transfers out of the operating account within a minute.
//   - Sandbox controls, as vendor sandboxes have: cut a batch now, value today; book an
//     incoming transfer nobody announced.
package sim

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/pgdb"
	"github.com/h2a26/go/services/payments/internal/rails"
	"github.com/h2a26/go/services/payments/internal/rails/sim/migrations"
)

// Operating is the stand-in bank's account the PSP pays into.
const Operating = "operating"

// DefaultFeeBps is the stand-in PSP's fee on a payment: 150 basis points, 1.5%.
const DefaultFeeBps = 150

// Store is the simulators' records.
type Store struct {
	Pool *pgxpool.Pool
	// FeeBps is the fee on a payment in basis points; 0 is DefaultFeeBps.
	FeeBps int64
	// PayoutFee is the payout rail's charge per transfer in sen; 0 is DefaultPayoutFee.
	PayoutFee int64
	Now       func() time.Time
}

// Migrate applies the simulators' schema (local only).
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	return pgdb.Migrate(ctx, pool, migrations.FS, ".")
}

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func (s *Store) fee(kind string, gross int64) int64 {
	bps := s.FeeBps
	if bps == 0 {
		bps = DefaultFeeBps
	}
	if kind != rails.Payment {
		return 0
	}
	return (gross*bps + 5_000) / 10_000
}

// RecordOp records money the PSP took (PAYMENT) or gave back (REFUND); idempotent on ref.
func (s *Store) RecordOp(ctx context.Context, rail, ref, kind string, amount int64, at time.Time) error {
	if kind != rails.Payment && kind != rails.Refund || amount <= 0 || ref == "" {
		return apperr.New(apperr.Invalid, "", fmt.Sprintf("operation %s %s %d", ref, kind, amount))
	}
	_, err := s.Pool.Exec(ctx, `INSERT INTO sim_psp_operations (rail, ref, kind, amount_minor, at) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (rail, ref) DO NOTHING`, rail, ref, kind, amount, at.UTC())
	return err
}

func random(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Cut puts every operation of rail before `before` not yet settled into a new batch paid
// on valueDate, and pays its net into the operating account. It returns "" when there is
// nothing to settle.
func (s *Store) Cut(ctx context.Context, rail string, before time.Time, valueDate string) (string, error) {
	if _, err := time.Parse(time.DateOnly, valueDate); err != nil {
		return "", apperr.New(apperr.Invalid, "", "value date is YYYY-MM-DD")
	}
	now := s.now()
	var id string
	err := pgdb.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('sim:cut:' || $1))`, rail); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT ref, kind, amount_minor, fee_minor FROM sim_psp_operations
			WHERE rail = $1 AND batch_id IS NULL AND at < $2 ORDER BY at, ref`, rail, before.UTC())
		if err != nil {
			return err
		}
		var lines []rails.Line
		var ref, kind string
		var amount, opFee int64
		if _, err := pgx.ForEachRow(rows, []any{&ref, &kind, &amount, &opFee}, func() error {
			l := rails.Line{Ref: ref, Kind: kind, Gross: amount, Fee: s.fee(kind, amount)}
			l.Net = l.Gross - l.Fee
			switch kind {
			case rails.Refund:
				l.Net = -l.Gross - l.Fee
			case rails.Chargeback:
				l.Fee = opFee
				l.Net = -l.Gross - l.Fee
			}
			lines = append(lines, l)
			return nil
		}); err != nil {
			return err
		}
		if len(lines) == 0 {
			return nil
		}
		day := rails.Day(now)
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM sim_psp_batches WHERE rail = $1 AND batch_id LIKE $2`,
			rail, fmt.Sprintf("%s-%s-%%", rail, day)).Scan(&n); err != nil {
			return err
		}
		id = fmt.Sprintf("%s-%s-%04d", rail, day, n+1)
		if _, err := tx.Exec(ctx, `INSERT INTO sim_psp_batches (rail, batch_id, value_date, cut_at) VALUES ($1, $2, $3, $4)`,
			rail, id, valueDate, now); err != nil {
			return err
		}
		var net int64
		for i, l := range lines {
			net += l.Net
			if _, err := tx.Exec(ctx, `INSERT INTO sim_psp_batch_lines (rail, batch_id, line, ref, kind, gross_minor, fee_minor, net_minor)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, rail, id, i+1, l.Ref, l.Kind, l.Gross, l.Fee, l.Net); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE sim_psp_operations SET batch_id = $3 WHERE rail = $1 AND ref = $2`, rail, l.Ref, id); err != nil {
				return err
			}
		}
		if net == 0 {
			return nil
		}
		_, err = tx.Exec(ctx, `INSERT INTO sim_bank_lines (account, bank_ref, value_date, amount_minor, reference, created_at)
			VALUES ($1, $2, $3, $4, $5, $6)`, Operating, "SB"+random(6), valueDate, net, id, now)
		return err
	})
	return id, err
}

// CutDaily cuts the operations of the days before today (MYT), paid the next business
// day after yesterday. It is what the PSP does each night; a missed night catches up.
func (s *Store) CutDaily(ctx context.Context, rail string) (string, error) {
	now := s.now()
	today := rails.Day(now)
	midnight, _ := time.ParseInLocation(time.DateOnly, today, rails.MYT)
	yesterday := midnight.AddDate(0, 0, -1).Format(time.DateOnly)
	return s.Cut(ctx, rail, midnight, rails.NextBusinessDay(yesterday, nil))
}

// Credit books money into a bank account from a payer nobody announced, value today.
func (s *Store) Credit(ctx context.Context, account string, amount int64, reference string) (string, error) {
	if account != Operating || amount == 0 || reference == "" || len(reference) > 140 {
		return "", apperr.New(apperr.Invalid, "", "an operating-account transfer needs a non-zero amount and a reference")
	}
	now := s.now()
	ref := "SB" + random(6)
	_, err := s.Pool.Exec(ctx, `INSERT INTO sim_bank_lines (account, bank_ref, value_date, amount_minor, reference, created_at)
		VALUES ($1, $2, $3, $4, $5, $6)`, account, ref, rails.Day(now), amount, reference, now)
	return ref, err
}

// Settlements is the stand-in PSP's settlement side (rails.Settlements).
type Settlements struct {
	Store *Store
	Name  string
}

var _ rails.Settlements = Settlements{}

// Rail is the PSP adapter's name.
func (a Settlements) Rail() string { return a.Name }

// Batches lists the batches cut after the one named, oldest first.
func (a Settlements) Batches(ctx context.Context, after string) ([]rails.BatchHeader, error) {
	rows, err := a.Store.Pool.Query(ctx, `SELECT batch_id, value_date::text FROM sim_psp_batches
		WHERE rail = $1 AND batch_id > $2 ORDER BY batch_id LIMIT 500`, a.Name, after)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[rails.BatchHeader])
}

// Batch returns one batch with its lines.
func (a Settlements) Batch(ctx context.Context, id string) (rails.Batch, error) {
	b := rails.Batch{}
	err := a.Store.Pool.QueryRow(ctx, `SELECT batch_id, value_date::text FROM sim_psp_batches WHERE rail = $1 AND batch_id = $2`,
		a.Name, id).Scan(&b.ID, &b.ValueDate)
	if errors.Is(err, pgx.ErrNoRows) {
		return b, apperr.New(apperr.NotFound, "", "no such settlement batch")
	}
	if err != nil {
		return b, err
	}
	rows, err := a.Store.Pool.Query(ctx, `SELECT ref, kind, gross_minor, fee_minor, net_minor FROM sim_psp_batch_lines
		WHERE rail = $1 AND batch_id = $2 ORDER BY line`, a.Name, id)
	if err != nil {
		return b, err
	}
	b.Lines, err = pgx.CollectRows(rows, pgx.RowToStructByPos[rails.Line])
	return b, err
}

// Bank is the stand-in bank (rails.BankStatements).
type Bank struct{ Store *Store }

var _ rails.BankStatements = Bank{}

// Accounts are the platform's accounts at the stand-in bank.
func (Bank) Accounts() []string { return []string{Operating} }

// Statement is a day's statement so far.
func (b Bank) Statement(ctx context.Context, account, day string) (rails.Statement, error) {
	st := rails.Statement{Account: account, Date: day}
	if _, err := time.Parse(time.DateOnly, day); err != nil || account != Operating {
		return st, apperr.New(apperr.Invalid, "", "statement of the operating account for a YYYY-MM-DD day")
	}
	if day > rails.Day(b.Store.now()) {
		return st, apperr.New(apperr.FailedPrecondition, "", "that day has not started")
	}
	if err := b.Store.Pool.QueryRow(ctx, `SELECT COALESCE(sum(amount_minor), 0) FROM sim_bank_lines
		WHERE account = $1 AND value_date < $2`, account, day).Scan(&st.Opening); err != nil {
		return st, err
	}
	rows, err := b.Store.Pool.Query(ctx, `SELECT bank_ref, value_date::text, amount_minor, reference FROM sim_bank_lines
		WHERE account = $1 AND value_date = $2 ORDER BY created_at, bank_ref`, account, day)
	if err != nil {
		return st, err
	}
	st.Lines, err = pgx.CollectRows(rows, pgx.RowToStructByPos[rails.BankLine])
	st.Closing = st.Opening
	for _, l := range st.Lines {
		st.Closing += l.Amount
	}
	return st, err
}

// Sandbox serves the simulators' controls (local only), as vendor sandboxes have:
//
//	POST /sandbox/settlements    cut a batch of everything not yet settled, value today
//	POST /sandbox/bank/credits   {"amount_minor": 1234, "reference": "..."}: an unannounced transfer
//	POST /sandbox/payees         {"bank_code", "account_number", "holder_name"}: an account the
//	                             payout rail's name check knows
//	POST /sandbox/disputes       {"payment_ref", "reason", "outcome": "WIN"|"LOSE", "amount_minor"?}:
//	                             a cardholder disputes a payment (disputes.go)
//	POST /sandbox/disputes/{id}/decide   decide a contested case now
func (s *Store) Sandbox(rail string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /sandbox/settlements", func(w http.ResponseWriter, r *http.Request) {
		now := s.now()
		id, err := s.Cut(r.Context(), rail, now.Add(time.Second), rails.Day(now))
		reply(w, map[string]string{"batch_id": id}, err)
	})
	mux.HandleFunc("POST /sandbox/payees", s.payeeSandbox)
	s.disputeSandbox(rail, mux)
	mux.HandleFunc("POST /sandbox/bank/credits", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Amount    int64  `json:"amount_minor"`
			Reference string `json:"reference"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		ref, err := s.Credit(r.Context(), Operating, in.Amount, in.Reference)
		reply(w, map[string]string{"bank_ref": ref}, err)
	})
	return mux
}

func reply(w http.ResponseWriter, v any, err error) {
	if err != nil {
		code := http.StatusInternalServerError
		if apperr.KindOf(err) == apperr.Invalid {
			code = http.StatusUnprocessableEntity
		}
		http.Error(w, err.Error(), code)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
