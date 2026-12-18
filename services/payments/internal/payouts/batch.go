package payouts

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/outbox"
	"github.com/h2a26/go/internal/pgdb"
	"github.com/h2a26/go/services/payments/internal/rails"
	"github.com/h2a26/go/services/payments/internal/store"
)

// Payout states (PAY-BR-28, 30). NETTED: the driver's debt took all of it; CANCELLED: a
// hold came before it was sent.
const (
	PayoutSkipped   = "SKIPPED"
	PayoutNetted    = "NETTED"
	PayoutCreated   = "CREATED"
	PayoutSubmitted = "SUBMITTED"
	PayoutPaid      = "PAID"
	PayoutFailed    = "FAILED"
	PayoutReturned  = "RETURNED"
	PayoutCancelled = "CANCELLED"
)

// Why a driver's payout was not sent.
const (
	SkipBelowMinimum = "BELOW_MINIMUM"
	SkipNoAccount    = "NO_ACCOUNT"
	SkipCoolOff      = "COOL_OFF"
	SkipHold         = "HOLD"
)

// FromAccount is the platform bank account payouts leave from (ledger bank:operating).
const FromAccount = "operating"

// ReasonDayNotClosed is the ledger's answer before a day is closed.
const ReasonDayNotClosed = "DAY_NOT_CLOSED"

// Payable is one driver's balances from the ledger (TSD §5.14), on each account's normal side.
type Payable struct {
	DriverID                          string
	ClosingPayable, ClosingReceivable int64
	CurrentPayable, CurrentReceivable int64
}

// Ledger is the ledger's GetPayables, one page after a driver ID; next is "" on the last.
type Ledger interface {
	Payables(ctx context.Context, day, after string) (ps []Payable, next string, err error)
}

var (
	meter        = otel.Meter("github.com/h2a26/go/services/payments/payouts")
	payoutsC, _  = meter.Int64Counter("rh_payouts_total", metric.WithDescription("Payouts by result"))
	amountC, _   = meter.Int64Counter("rh_payouts_amount_minor", metric.WithDescription("Payout amounts by result, in sen"))
	batchAgeG, _ = meter.Float64Gauge("rh_payout_batch_age_seconds", metric.WithUnit("s"),
		metric.WithDescription("Time since the last payout batch was made"))
)

func count(ctx context.Context, result string, amount int64) {
	payoutsC.Add(ctx, 1, metric.WithAttributes(attribute.String("result", result)))
	amountC.Add(ctx, amount, metric.WithAttributes(attribute.String("result", result)))
}

// Split is the batch's arithmetic for one driver (TSD §5.14): a reversal posted since the
// close is never paid out, and the debt is netted first.
func Split(p Payable) (available, netting, amount int64) {
	available = min(p.ClosingPayable, p.CurrentPayable)
	if available <= 0 {
		return 0, 0, 0
	}
	netting = max(min(available, p.ClosingReceivable, p.CurrentReceivable), 0)
	return available, netting, available - netting
}

// dueDay is the day whose batch is due at now, given the last batch made ("" for none):
// the day after the last, once PAY-P-21 has passed; with no batch yet, the latest day
// whose time has come (history before the first batch is not paid by batch).
func dueDay(last string, now time.Time, after time.Duration) string {
	latest := rails.Day(now.Add(-after))
	if last == "" {
		return latest
	}
	t, _ := time.Parse(time.DateOnly, last)
	next := t.AddDate(0, 0, 1).Format(time.DateOnly)
	if next > latest {
		return ""
	}
	return next
}

// Batch makes the payout batch of the next due day, if any (job payments:payout-batch,
// PAY-BR-28), and returns the day made. A day the ledger has not closed waits.
func (s *Service) Batch(ctx context.Context) (string, error) {
	now := s.now()
	var last, made *time.Time
	if err := s.Pool.QueryRow(ctx, `SELECT max(day), max(created_at) FROM payout_batches`).Scan(&last, &made); err != nil {
		return "", err
	}
	lastDay := ""
	if last != nil {
		lastDay = last.Format(time.DateOnly)
		batchAgeG.Record(ctx, now.Sub(*made).Seconds())
	}
	day := dueDay(lastDay, now, s.params().BatchAfter)
	if day == "" {
		return "", nil
	}
	after := ""
	for {
		ps, next, err := s.Ledger.Payables(ctx, day, after)
		if apperr.ReasonOf(err) == ReasonDayNotClosed {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		for _, p := range ps {
			if err := s.payOne(ctx, day, p, now); err != nil {
				return "", err
			}
		}
		if next == "" {
			break
		}
		after = next
	}
	err := pgdb.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO payout_batches (day, drivers, created, skipped, amount_minor, netting_minor, created_at)
			SELECT $1::date, count(*), count(*) FILTER (WHERE state NOT IN ('SKIPPED','NETTED')), count(*) FILTER (WHERE state = 'SKIPPED'),
			  coalesce(sum(amount_minor), 0), coalesce(sum(netting_minor), 0), $2
			FROM payouts WHERE day = $1::date ON CONFLICT (day) DO NOTHING`, day, now)
		return err
	})
	if err == nil {
		slog.InfoContext(ctx, "payout batch made", "day", day)
	}
	return day, err
}

// payOne records one driver's payout of day: skipped with its reason, netted, or created
// with its instruction. A driver already done that day is left as it is.
func (s *Service) payOne(ctx context.Context, day string, p Payable, now time.Time) error {
	available, netting, amount := Split(p)
	if available <= 0 {
		return nil
	}
	pr := s.params()
	return pgdb.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var done bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM payouts WHERE driver_id = $1 AND day = $2)`, p.DriverID, day).
			Scan(&done); err != nil || done {
			return err
		}
		skip := ""
		var held bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM payout_holds WHERE driver_id = $1 AND state <> 'RELEASED')`,
			p.DriverID).Scan(&held); err != nil {
			return err
		}
		acct, ok, err := s.Current(ctx, tx, OwnerDriver, p.DriverID)
		if err != nil {
			return err
		}
		switch {
		case held:
			skip = SkipHold
		case !ok || acct.State != AccountActive:
			skip = SkipNoAccount
		case acct.CoolOffUntil.After(now):
			skip = SkipCoolOff
		case amount > 0 && amount < pr.MinPayout:
			skip = SkipBelowMinimum
		}
		id := uuid.Must(uuid.NewV7()).String()
		state, sent := PayoutCreated, amount
		switch {
		case skip != "":
			state, sent = PayoutSkipped, 0
		case amount == 0:
			state = PayoutNetted
		}
		var acctID, insID any
		if ok {
			acctID = acct.ID
		}
		if state == PayoutCreated {
			ins := uuid.Must(uuid.NewV7()).String()
			insID = ins
			if _, err := tx.Exec(ctx, `INSERT INTO payment_instructions (id, kind, direction, rail, party_type, party_id, amount_minor,
				idempotency_key, source_type, source_id, ledger_ref, state, from_account, created_at, updated_at)
				VALUES ($1, 'PAYOUT', 'OUT', $2, 'DRIVER', $3, $4, $5, 'PAYOUT', $6, $7, 'CREATED', $8, $9, $9)`,
				ins, s.Rail.Rail(), p.DriverID, sent, "payout:"+id, id, "payout:"+id+":paid", FromAccount, now); err != nil {
				return err
			}
		}
		var skipV any
		if skip != "" {
			skipV = skip
		}
		if _, err := tx.Exec(ctx, `INSERT INTO payouts (id, driver_id, day, available_minor, netting_minor, amount_minor, state,
			skip_reason, bank_account_id, instruction_id, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $11)`,
			id, p.DriverID, day, available, netting, sent, state, skipV, acctID, insID, now); err != nil {
			return err
		}
		result := state
		if skip != "" {
			result = "SKIPPED_" + skip
		}
		count(ctx, result, sent)
		if netting+sent == 0 {
			return nil
		}
		// The ledger reserves the payout and settles the debt: the journal moves netting +
		// sent out of driver_payable.
		if err := store.Expect(ctx, tx, "payout:"+id+":reserve", "driver_payable:"+p.DriverID, netting+sent, 0,
			s.Rail.Rail(), day, now); err != nil {
			return err
		}
		return outbox.Write(ctx, tx, outbox.Message{Topic: Topic, Key: id, Payload: &paymentsv1.PayoutRequested{
			PayoutId: id, DriverId: p.DriverID, Day: day, AmountMinor: sent, NettingMinor: netting, Rail: s.Rail.Rail(),
			AtMs: now.UnixMilli()}})
	})
}
