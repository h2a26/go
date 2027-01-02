// Package recon is three-way reconciliation (payments-ledger TSD §5.13, ADR-0021 D7,
// PAY-FR-10, PAY-BR-24..26): payment instructions against the ledger, against the rails'
// settlement batches, and the batches against the bank statements. Matches post the
// settlement and bank journals through payment.settlement.v1; money nobody explains goes to
// suspense and opens a break for Finance; breaks matching can still clear clear themselves.
package recon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/internal/outbox"
	"github.com/h2a26/go/internal/pgdb"
	"github.com/h2a26/go/services/payments/internal/domain"
	"github.com/h2a26/go/services/payments/internal/rails"
	"github.com/h2a26/go/services/payments/internal/store"
)

// Topic carries the settlement and bank journals' events.
const Topic = "payment.settlement.v1"

// Break kinds.
const (
	NotAccepted     = "NOT_ACCEPTED"
	NotSettled      = "NOT_SETTLED"
	NotInBank       = "NOT_IN_BANK"
	NotInLedger     = "NOT_IN_LEDGER"
	LedgerDiffers   = "LEDGER_DIFFERS"
	AmountMismatch  = "AMOUNT_MISMATCH"
	UnknownLine     = "UNKNOWN_SETTLEMENT_LINE"
	UnexplainedBank = "UNEXPLAINED_BANK_LINE"
)

// Kinds lists every break kind.
var Kinds = []string{NotAccepted, NotSettled, NotInBank, NotInLedger, LedgerDiffers, AmountMismatch, UnknownLine, UnexplainedBank}

// Suspense reports whether a break kind's money was booked to suspense, so it is resolved
// only by a journal that moves it (PAY-BR-25).
func Suspense(kind string) bool {
	return kind == AmountMismatch || kind == UnknownLine || kind == UnexplainedBank
}

// Resolutions and reasons.
const (
	Matched  = "MATCHED"
	Adjusted = "ADJUSTED"
	NoAction = "NO_ACTION"

	ReasonBreakNotFound      = "BREAK_NOT_FOUND"
	ReasonBreakResolved      = "BREAK_RESOLVED"
	ReasonAdjustmentRequired = "ADJUSTMENT_REQUIRED"
	ReasonJournalNotFound    = "JOURNAL_NOT_FOUND"
	ledgerGrace              = time.Hour
	acceptGrace              = time.Hour
	lookupBatch              = 500
	expectationsPerRun       = 5000
	statementLookbackDays    = 31
	settlementClearingPrefix = "settlement_clearing:"
	bankAccountPrefix        = "bank:"
)

// JournalAmount is what the ledger posted for a journal on an account.
type JournalAmount struct{ Debit, Credit int64 }

// Day is the open breaks of one business date, for month close.
type Day struct {
	Date  string
	Count int
	Minor int64
}

// Ledger is what reconciliation asks the ledger.
type Ledger interface {
	// LookupJournals returns the posted journals among refs, with their amounts on
	// account (the journal's total with no account).
	LookupJournals(ctx context.Context, account string, refs []string) (map[string]JournalAmount, error)
	ReportReconStatus(ctx context.Context, days []Day) error
}

// Engine runs reconciliation.
type Engine struct {
	Pool        *pgxpool.Pool
	Settlements []rails.Settlements
	Banks       []rails.BankStatements
	Ledger      Ledger
	// Params is the active PAY-P-18 and PAY-P-20; nil is the default.
	Params func() domain.ReconParams
	Now    func() time.Time
}

// Summary is what one run did.
type Summary struct {
	Batches, BankLines, Confirmed, Opened, Cleared, Open int
	At                                                   time.Time
}

var (
	meter      = otel.Meter("github.com/h2a26/go/services/payments")
	breaksG, _ = meter.Int64Gauge("rh_recon_breaks",
		metric.WithDescription("Open reconciliation breaks by kind and age (TSD §5.13)"))
	runsC, _  = meter.Int64Counter("rh_recon_runs_total", metric.WithDescription("Reconciliation runs by result"))
	staleG, _ = meter.Int64Gauge("rh_payment_instructions_submitted_stale",
		metric.WithDescription("Payment instructions SUBMITTED for over an hour"))
)

func (e *Engine) now() time.Time {
	if e.Now != nil {
		return e.Now().UTC()
	}
	return time.Now().UTC()
}

func (e *Engine) params() domain.ReconParams {
	if e.Params == nil {
		return domain.DefaultReconParams()
	}
	return e.Params().Effective()
}

// Run reconciles once. Runs are serialised across replicas by an advisory lock; each step
// is idempotent, so a failed run is finished by the next.
func (e *Engine) Run(ctx context.Context) (sum Summary, err error) {
	defer func() {
		result := "ok"
		if err != nil {
			result = "error"
		}
		runsC.Add(ctx, 1, metric.WithAttributes(attribute.String("result", result)))
	}()
	conn, err := e.Pool.Acquire(ctx)
	if err != nil {
		return sum, err
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(hashtext('payments:recon'))`); err != nil {
		return sum, err
	}
	defer func() {
		_, _ = conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock(hashtext('payments:recon'))`)
	}()
	now := e.now()
	sum.At = now
	for _, src := range e.Settlements {
		n, err := e.importBatches(ctx, src, now)
		sum.Batches += n
		if err != nil {
			return sum, fmt.Errorf("settlement %s: %w", src.Rail(), err)
		}
	}
	for _, bank := range e.Banks {
		n, err := e.importBank(ctx, bank, now)
		sum.BankLines += n
		if err != nil {
			return sum, fmt.Errorf("bank statements: %w", err)
		}
	}
	if sum.Confirmed, err = e.checkLedger(ctx, now); err != nil {
		return sum, fmt.Errorf("ledger: %w", err)
	}
	if sum.Opened, sum.Cleared, err = e.age(ctx, now); err != nil {
		return sum, err
	}
	days, err := e.openDays(ctx)
	if err != nil {
		return sum, err
	}
	for _, d := range days {
		sum.Open += d.Count
	}
	if err := e.Ledger.ReportReconStatus(ctx, days); err != nil {
		return sum, fmt.Errorf("report to the ledger: %w", err)
	}
	if _, err := e.Pool.Exec(ctx, `INSERT INTO recon_runs (id, last_run_at) VALUES (true, $1)
		ON CONFLICT (id) DO UPDATE SET last_run_at = EXCLUDED.last_run_at`, now); err != nil {
		return sum, err
	}
	e.record(ctx, now)
	slog.InfoContext(ctx, "reconciliation run", "batches", sum.Batches, "bank_lines", sum.BankLines,
		"journals_confirmed", sum.Confirmed, "breaks_opened", sum.Opened, "breaks_cleared", sum.Cleared, "open_breaks", sum.Open)
	return sum, nil
}

func openBreak(ctx context.Context, tx pgx.Tx, kind, rail, subject string, amount int64, day string, now time.Time) (bool, error) {
	if amount < 0 {
		amount = -amount
	}
	tag, err := tx.Exec(ctx, `INSERT INTO recon_breaks (id, kind, rail, subject, amount_minor, subject_date, detected_at, state)
		VALUES ($1, $2, $3, $4, $5, $6, $7, 'OPEN') ON CONFLICT (kind, subject) DO NOTHING`,
		uuid.Must(uuid.NewV7()), kind, rail, subject, amount, day, now)
	return tag.RowsAffected() == 1, err
}

// importBatches reads the batches a rail cut since the last one imported.
func (e *Engine) importBatches(ctx context.Context, src rails.Settlements, now time.Time) (int, error) {
	var after string
	if err := e.Pool.QueryRow(ctx, `SELECT coalesce(max(batch_id), '') FROM settlement_batches WHERE rail = $1`,
		src.Rail()).Scan(&after); err != nil {
		return 0, err
	}
	hs, err := src.Batches(ctx, after)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, h := range hs {
		b, err := src.Batch(ctx, h.ID)
		if err != nil {
			return n, err
		}
		done, err := e.importBatch(ctx, src.Rail(), b, now)
		if err != nil {
			return n, err
		}
		if done {
			n++
		}
	}
	return n, nil
}

func sign(kind string, amount int64) int64 {
	if kind == rails.Refund || kind == rails.Chargeback {
		return -amount
	}
	return amount
}

func wants(lineKind, insKind string) bool {
	switch lineKind {
	case rails.Refund:
		return insKind == store.InsRefund
	case rails.Chargeback:
		return insKind == store.InsChargeback
	case rails.ChargebackReversal:
		return insKind == store.InsChargebackReversal
	}
	return insKind == store.InsCapture || insKind == store.InsMIT || insKind == store.InsCollection
}

// importBatch matches one batch's lines to instructions and writes its journal's event,
// all in one transaction (step 1).
func (e *Engine) importBatch(ctx context.Context, rail string, b rails.Batch, now time.Time) (bool, error) {
	if _, err := time.Parse(time.DateOnly, b.ValueDate); err != nil || b.ID == "" {
		return false, apperr.New(apperr.Invalid, "", fmt.Sprintf("settlement batch %q with value date %q", b.ID, b.ValueDate))
	}
	imported := false
	err := pgdb.InTx(ctx, e.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO settlement_batches (rail, batch_id, value_date, gross_minor, fee_minor, net_minor,
			unexplained_minor, lines, matched_lines, imported_at) VALUES ($1, $2, $3, 0, 0, 0, 0, 0, 0, $4)
			ON CONFLICT DO NOTHING`, rail, b.ID, b.ValueDate, now)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		imported = true
		var payments, refunds, fees, chargebacks, net, gross int64
		matched := 0
		for i, l := range b.Lines {
			if l.Kind != rails.Chargeback {
				fees += l.Fee // a dispute's fee is the chargeback's, below
			}
			net += l.Net
			gross += sign(l.Kind, l.Gross)
			var id, kind string
			var amount int64
			err := tx.QueryRow(ctx, `SELECT id::text, kind, amount_minor FROM payment_instructions
				WHERE rail = $1 AND provider_ref = $2 AND state = 'ACCEPTED' FOR UPDATE`, rail, l.Ref).Scan(&id, &kind, &amount)
			match := "UNKNOWN"
			switch {
			case errors.Is(err, pgx.ErrNoRows):
			case err != nil:
				return err
			case wants(l.Kind, kind):
				match = "MATCHED"
				if amount != l.Gross {
					match = "AMOUNT_MISMATCH"
				}
				switch l.Kind {
				case rails.Refund:
					refunds += amount
				case rails.Chargeback:
					chargebacks += amount + l.Fee
				case rails.ChargebackReversal:
					chargebacks -= amount
				default:
					payments += amount
				}
				matched++
				if _, err := tx.Exec(ctx, `UPDATE payment_instructions SET state = 'SETTLED', batch_id = $2, value_date = $3,
					updated_at = $4 WHERE id = $1`, id, b.ID, b.ValueDate, now); err != nil {
					return err
				}
			}
			var insID any
			if match != "UNKNOWN" {
				insID = id
			}
			if _, err := tx.Exec(ctx, `INSERT INTO settlement_lines (rail, batch_id, line, provider_ref, kind, gross_minor, fee_minor,
				net_minor, instruction_id, match) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
				rail, b.ID, i+1, l.Ref, l.Kind, l.Gross, l.Fee, l.Net, insID, match); err != nil {
				return err
			}
			subject := fmt.Sprintf("%s:%s:%d", rail, b.ID, i+1)
			switch match {
			case "AMOUNT_MISMATCH":
				_, err = openBreak(ctx, tx, AmountMismatch, rail, subject, l.Gross-amount, b.ValueDate, now)
			case "UNKNOWN":
				_, err = openBreak(ctx, tx, UnknownLine, rail, subject, l.Gross, b.ValueDate, now)
			}
			if err != nil {
				return err
			}
		}
		// Whatever the matched instructions and fees do not explain is suspense, so the
		// journal always balances against what the rail actually paid.
		unexplained := net - (payments - refunds - fees - chargebacks)
		if _, err := tx.Exec(ctx, `UPDATE settlement_batches SET gross_minor = $3, fee_minor = $4, net_minor = $5,
			unexplained_minor = $6, lines = $7, matched_lines = $8 WHERE rail = $1 AND batch_id = $2`,
			rail, b.ID, gross, fees, net, unexplained, len(b.Lines), matched); err != nil {
			return err
		}
		if payments == 0 && refunds == 0 && fees == 0 && chargebacks == 0 && unexplained == 0 {
			return nil
		}
		debit, credit := max(net, 0), max(-net, 0)
		if err := store.Expect(ctx, tx, "settle:"+rail+":"+b.ID, settlementClearingPrefix+rail, debit, credit, rail,
			b.ValueDate, now); err != nil {
			return err
		}
		return outbox.Write(ctx, tx, outbox.Message{Topic: Topic, Key: rail, Payload: &paymentsv1.SettlementBatchReconciled{
			Rail: rail, BatchId: b.ID, ValueDate: b.ValueDate, PaymentsMinor: payments, RefundsMinor: refunds, FeesMinor: fees,
			UnexplainedMinor: unexplained, NetMinor: net, ChargebacksMinor: chargebacks, AtMs: now.UnixMilli()}})
	})
	if err == nil && imported {
		slog.InfoContext(ctx, "settlement batch reconciled", "rail", rail, "batch_id", b.ID, "lines", len(b.Lines))
	}
	return imported, err
}

// importBank reads each account's statements from the last complete day to today
// (step 2); today is read again each run, and lines are unique by the bank's reference.
func (e *Engine) importBank(ctx context.Context, bank rails.BankStatements, now time.Time) (int, error) {
	today := rails.Day(now)
	n := 0
	for _, acct := range bank.Accounts() {
		var through time.Time
		err := e.Pool.QueryRow(ctx, `SELECT complete_through FROM bank_cursor WHERE account = $1`, acct).Scan(&through)
		start := today
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			// The first run starts today: the days before it were never this system's.
			t, _ := time.Parse(time.DateOnly, today)
			if _, err := e.Pool.Exec(ctx, `INSERT INTO bank_cursor (account, complete_through) VALUES ($1, $2)
				ON CONFLICT (account) DO NOTHING`, acct, t.AddDate(0, 0, -1)); err != nil {
				return n, err
			}
		case err != nil:
			return n, err
		default:
			start = through.AddDate(0, 0, 1).Format(time.DateOnly)
			t, _ := time.Parse(time.DateOnly, today)
			if floor := t.AddDate(0, 0, -statementLookbackDays).Format(time.DateOnly); start < floor {
				start = floor
			}
		}
		for day := start; day <= today; day = nextDay(day) {
			st, err := bank.Statement(ctx, acct, day)
			if err != nil {
				return n, err
			}
			for _, l := range st.Lines {
				done, err := e.importBankLine(ctx, acct, l, now)
				if err != nil {
					return n, err
				}
				if done {
					n++
				}
			}
			if day < today {
				if _, err := e.Pool.Exec(ctx, `INSERT INTO bank_cursor (account, complete_through) VALUES ($1, $2)
					ON CONFLICT (account) DO UPDATE SET complete_through = EXCLUDED.complete_through`, acct, day); err != nil {
					return n, err
				}
			}
		}
	}
	return n, nil
}

func nextDay(day string) string {
	t, _ := time.Parse(time.DateOnly, day)
	return t.AddDate(0, 0, 1).Format(time.DateOnly)
}

// importBankLine matches one bank line to the batch its reference names.
func (e *Engine) importBankLine(ctx context.Context, acct string, l rails.BankLine, now time.Time) (bool, error) {
	if l.Ref == "" || l.Amount == 0 {
		return false, apperr.New(apperr.Invalid, "", "a bank line without a reference or an amount")
	}
	imported, explained := false, false
	err := pgdb.InTx(ctx, e.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO bank_lines (account, bank_ref, value_date, amount_minor, reference, imported_at)
			VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT DO NOTHING`, acct, l.Ref, l.ValueDate, l.Amount, l.Reference, now)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		imported = true
		if explained, err = matchTransfer(ctx, tx, acct, l); err != nil || explained {
			return err
		}
		var rail, batch string
		err = tx.QueryRow(ctx, `SELECT rail, batch_id FROM settlement_batches
			WHERE batch_id = $1 AND net_minor = $2 AND bank_ref IS NULL FOR UPDATE`, strings.TrimSpace(l.Reference), l.Amount).
			Scan(&rail, &batch)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			if _, err := openBreak(ctx, tx, UnexplainedBank, bankAccountPrefix+acct, acct+":"+l.Ref, l.Amount, l.ValueDate, now); err != nil {
				return err
			}
		case err != nil:
			return err
		default:
			explained = true
			if _, err := tx.Exec(ctx, `UPDATE settlement_batches SET bank_account = $3, bank_ref = $4 WHERE rail = $1 AND batch_id = $2`,
				rail, batch, acct, l.Ref); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE bank_lines SET rail = $3, batch_id = $4 WHERE account = $1 AND bank_ref = $2`,
				acct, l.Ref, rail, batch); err != nil {
				return err
			}
		}
		debit, credit := max(l.Amount, 0), max(-l.Amount, 0)
		if err := store.Expect(ctx, tx, "bank:"+acct+":"+l.Ref, bankAccountPrefix+acct, debit, credit, bankAccountPrefix+acct,
			l.ValueDate, now); err != nil {
			return err
		}
		return outbox.Write(ctx, tx, outbox.Message{Topic: Topic, Key: acct, Payload: &paymentsv1.BankLineReconciled{
			Account: acct, BankRef: l.Ref, ValueDate: l.ValueDate, AmountMinor: l.Amount, Rail: rail, BatchId: batch,
			AtMs: now.UnixMilli()}})
	})
	if err == nil && imported {
		slog.InfoContext(ctx, "bank line reconciled", "bank_account", acct, "bank_ref", l.Ref, "matched", explained)
	}
	return imported, err
}

// matchTransfer matches a line of money the platform sent (a payout, later a bank-transfer
// refund) to its instruction, whose ID is the rail's reference (TSD §5.14): the transfer,
// "{id}:fee", or "return:{id}". The ledger posts these from the payout's own events, so a
// matched line is neither posted nor expected here.
func matchTransfer(ctx context.Context, tx pgx.Tx, acct string, l rails.BankLine) (bool, error) {
	ref := strings.TrimSpace(l.Reference)
	col, id := "bank_ref", ref
	switch {
	case strings.HasPrefix(ref, "return:"):
		col, id = "return_bank_ref", strings.TrimPrefix(ref, "return:")
	case strings.HasSuffix(ref, ":fee"):
		col, id = "fee_bank_ref", strings.TrimSuffix(ref, ":fee")
	}
	if _, err := uuid.Parse(id); err != nil {
		return false, nil //nolint:nilerr // not an instruction's reference
	}
	var amountOK string
	switch col {
	case "bank_ref":
		amountOK = "amount_minor = -$2::bigint"
	case "fee_bank_ref":
		amountOK = "$2::bigint < 0 AND (fee_minor IS NULL OR fee_minor = -$2::bigint)"
	default:
		amountOK = "amount_minor = $2::bigint"
	}
	var rail string
	err := tx.QueryRow(ctx, `SELECT rail FROM payment_instructions WHERE id = $1::uuid AND from_account = $3
		AND `+col+` IS NULL AND `+amountOK+` FOR UPDATE`, id, l.Amount, acct).Scan(&rail)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `UPDATE payment_instructions SET `+col+` = $2 WHERE id = $1::uuid`, id, l.Ref); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `UPDATE bank_lines SET rail = $3, instruction_id = $4 WHERE account = $1 AND bank_ref = $2`,
		acct, l.Ref, rail, id); err != nil {
		return false, err
	}
	slog.InfoContext(ctx, "bank line matched a transfer", "bank_account", acct, "bank_ref", l.Ref, "instruction_id", id)
	return true, nil
}

type expectation struct {
	ref, account, rail, day string
	debit, credit           int64
	created                 time.Time
}

// checkLedger looks up the journals payments expects (step 3).
func (e *Engine) checkLedger(ctx context.Context, now time.Time) (int, error) {
	rows, err := e.Pool.Query(ctx, `SELECT external_ref, account, rail, subject_date::text, debit_minor, credit_minor, created_at
		FROM ledger_expectations WHERE confirmed_at IS NULL ORDER BY created_at LIMIT $1`, expectationsPerRun)
	if err != nil {
		return 0, err
	}
	var all []expectation
	var x expectation
	if _, err := pgx.ForEachRow(rows, []any{&x.ref, &x.account, &x.rail, &x.day, &x.debit, &x.credit, &x.created}, func() error {
		all = append(all, x)
		return nil
	}); err != nil {
		return 0, err
	}
	byAccount := map[string][]expectation{}
	for _, x := range all {
		byAccount[x.account] = append(byAccount[x.account], x)
	}
	accounts := make([]string, 0, len(byAccount))
	for a := range byAccount {
		accounts = append(accounts, a)
	}
	sort.Strings(accounts)
	confirmed := 0
	for _, acct := range accounts {
		xs := byAccount[acct]
		for i := 0; i < len(xs); i += lookupBatch {
			chunk := xs[i:min(i+lookupBatch, len(xs))]
			refs := make([]string, len(chunk))
			for j, x := range chunk {
				refs[j] = x.ref
			}
			found, err := e.Ledger.LookupJournals(ctx, acct, refs)
			if err != nil {
				return confirmed, err
			}
			err = pgdb.InTx(ctx, e.Pool, func(tx pgx.Tx) error {
				for _, x := range chunk {
					got, ok := found[x.ref]
					switch {
					case ok && got.Debit == x.debit && got.Credit == x.credit:
						confirmed++
					case ok:
						if _, err := openBreak(ctx, tx, LedgerDiffers, x.rail, x.ref, max(x.debit, x.credit), x.day, now); err != nil {
							return err
						}
						slog.WarnContext(ctx, "ledger journal differs from what payments expects", "external_ref", x.ref,
							"account", acct, "want_debit", x.debit, "want_credit", x.credit, "debit", got.Debit, "credit", got.Credit)
					default:
						if now.Sub(x.created) >= ledgerGrace {
							if _, err := openBreak(ctx, tx, NotInLedger, x.rail, x.ref, max(x.debit, x.credit), x.day, now); err != nil {
								return err
							}
						}
						continue
					}
					if _, err := tx.Exec(ctx, `UPDATE ledger_expectations SET confirmed_at = $2 WHERE external_ref = $1`, x.ref, now); err != nil {
						return err
					}
				}
				return nil
			})
			if err != nil {
				return confirmed, err
			}
		}
	}
	return confirmed, nil
}

// age opens the breaks of things not yet matched within their windows and clears those
// that matched since (step 4).
func (e *Engine) age(ctx context.Context, now time.Time) (opened, cleared int, err error) {
	p := e.params()
	hol := p.HolidaySet()
	today := rails.Day(now)
	err = pgdb.InTx(ctx, e.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO recon_breaks (id, kind, rail, subject, amount_minor, subject_date, detected_at, state)
			SELECT gen_random_uuid(), $1, rail, id::text, amount_minor, (created_at AT TIME ZONE 'Asia/Kuala_Lumpur')::date, $2, 'OPEN'
			FROM payment_instructions WHERE state = 'SUBMITTED' AND created_at < $3
			ON CONFLICT (kind, subject) DO NOTHING`, NotAccepted, now, now.Add(-acceptGrace))
		if err != nil {
			return err
		}
		opened += int(tag.RowsAffected())

		rows, err := tx.Query(ctx, `SELECT id::text, rail, amount_minor, accepted_at FROM payment_instructions
			WHERE state = 'ACCEPTED' AND accepted_at < $1`, now.Add(-24*time.Hour))
		if err != nil {
			return err
		}
		type due struct {
			subject, rail, day string
			amount             int64
		}
		var late []due
		var id, rail string
		var amount int64
		var at time.Time
		if _, err := pgx.ForEachRow(rows, []any{&id, &rail, &amount, &at}, func() error {
			day := rails.Day(at)
			if rails.AddBusinessDays(day, p.SettlementDays, hol) < today {
				late = append(late, due{id, rail, day, amount})
			}
			return nil
		}); err != nil {
			return err
		}
		rows, err = tx.Query(ctx, `SELECT rail, batch_id, net_minor, value_date::text FROM settlement_batches
			WHERE bank_ref IS NULL AND net_minor <> 0`)
		if err != nil {
			return err
		}
		var unbanked []due
		var batch, value string
		if _, err := pgx.ForEachRow(rows, []any{&rail, &batch, &amount, &value}, func() error {
			if rails.AddBusinessDays(value, p.BankDays, hol) < today {
				unbanked = append(unbanked, due{rail + ":" + batch, rail, value, amount})
			}
			return nil
		}); err != nil {
			return err
		}
		// A transfer the rail paid that the bank has not shown (PAY-P-18's bank days).
		rows, err = tx.Query(ctx, `SELECT id::text, rail, amount_minor, value_date::text FROM payment_instructions
			WHERE state = 'SETTLED' AND from_account IS NOT NULL AND bank_ref IS NULL AND value_date IS NOT NULL`)
		if err != nil {
			return err
		}
		if _, err := pgx.ForEachRow(rows, []any{&id, &rail, &amount, &value}, func() error {
			if rails.AddBusinessDays(value, p.BankDays, hol) < today {
				unbanked = append(unbanked, due{id, rail, value, amount})
			}
			return nil
		}); err != nil {
			return err
		}
		for _, d := range late {
			ok, err := openBreak(ctx, tx, NotSettled, d.rail, d.subject, d.amount, d.day, now)
			if err != nil {
				return err
			}
			if ok {
				opened++
			}
		}
		for _, d := range unbanked {
			ok, err := openBreak(ctx, tx, NotInBank, d.rail, d.subject, d.amount, d.day, now)
			if err != nil {
				return err
			}
			if ok {
				opened++
			}
		}
		// Clear what has matched since.
		tag, err = tx.Exec(ctx, `UPDATE recon_breaks b SET state = 'RESOLVED', resolution = 'MATCHED', resolved_at = $1
			WHERE b.state = 'OPEN' AND (
			  (b.kind = $2 AND EXISTS (SELECT 1 FROM payment_instructions i WHERE i.id::text = b.subject AND i.state <> 'SUBMITTED')) OR
			  (b.kind = $3 AND EXISTS (SELECT 1 FROM payment_instructions i WHERE i.id::text = b.subject AND i.state <> 'ACCEPTED')) OR
			  (b.kind = $4 AND EXISTS (SELECT 1 FROM settlement_batches s WHERE s.rail || ':' || s.batch_id = b.subject AND s.bank_ref IS NOT NULL)) OR
			  (b.kind = $4 AND EXISTS (SELECT 1 FROM payment_instructions i WHERE i.id::text = b.subject AND i.bank_ref IS NOT NULL)) OR
			  (b.kind = $5 AND EXISTS (SELECT 1 FROM ledger_expectations x WHERE x.external_ref = b.subject AND x.confirmed_at IS NOT NULL)))`,
			now, NotAccepted, NotSettled, NotInBank, NotInLedger)
		if err != nil {
			return err
		}
		cleared = int(tag.RowsAffected())
		return nil
	})
	return opened, cleared, err
}

// openDays totals the open breaks per business date of what they are about.
func (e *Engine) openDays(ctx context.Context) ([]Day, error) {
	rows, err := e.Pool.Query(ctx, `SELECT subject_date::text, count(*)::int, sum(amount_minor) FROM recon_breaks
		WHERE state = 'OPEN' GROUP BY subject_date ORDER BY subject_date`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Day])
}

// ageBucket is a break's age for rh_recon_breaks and ListBreaks.
const ageSQL = `CASE WHEN detected_at > $1::timestamptz - interval '1 day' THEN '0-1d'
	WHEN detected_at > $1::timestamptz - interval '3 days' THEN '1-3d' ELSE '3d+' END`

// Ages are the age buckets.
var Ages = []string{"0-1d", "1-3d", "3d+"}

// record sets the gauges from the open breaks.
func (e *Engine) record(ctx context.Context, now time.Time) {
	counts, err := e.Counts(ctx, now)
	if err != nil {
		slog.WarnContext(ctx, "reconciliation metrics", obs.Err(err))
		return
	}
	got := map[[2]string]int{}
	for _, c := range counts {
		got[[2]string{c.Kind, c.Age}] = c.Count
	}
	for _, k := range Kinds {
		for _, a := range Ages {
			breaksG.Record(ctx, int64(got[[2]string{k, a}]), metric.WithAttributes(attribute.String("kind", k), attribute.String("age", a)))
		}
	}
	var stale int64
	if err := e.Pool.QueryRow(ctx, `SELECT count(*) FROM payment_instructions WHERE state = 'SUBMITTED' AND created_at < $1`,
		now.Add(-acceptGrace)).Scan(&stale); err == nil {
		staleG.Record(ctx, stale)
	}
}
