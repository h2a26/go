package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/services/ledger/internal/postings"
)

// StatementMaxDays bounds one driver statement (a month is at most 31).
const StatementMaxDays = 93

// StatementLine is one kind of movement and its signed effect on what the driver is owed.
type StatementLine struct {
	Kind   string
	Amount int64
}

// DriverStatement is what the platform owed a driver, net of what they owed it, at the
// start and end of a period, and what moved it (TSD §5.14, PAY-BR-10, 11). It is built from
// the lines on the driver's own two accounts, so opening + earnings − deductions − paid +
// returned + debt paid = closing always holds.
type DriverStatement struct {
	Opening, Closing  int64
	Earnings          []StatementLine
	Deductions        []StatementLine
	PaidOut, Returned int64
	DebtPaid          int64
	Provisional       bool
}

// DriverStatement builds a driver's statement over business dates from..to.
func (s Store) DriverStatement(ctx context.Context, driverID, from, to string) (DriverStatement, error) {
	f, err1 := time.Parse(time.DateOnly, from)
	t, err2 := time.Parse(time.DateOnly, to)
	if err1 != nil || err2 != nil || t.Before(f) || t.Sub(f) > StatementMaxDays*24*time.Hour {
		return DriverStatement{}, apperr.New(apperr.Invalid, "", fmt.Sprintf("from..to are dates, at most %d days apart", StatementMaxDays))
	}
	payable, receivable := postings.DriverPayable(driverID), postings.DriverCommissionReceivable(driverID)
	if _, err := postings.Describe(payable); err != nil {
		return DriverStatement{}, apperr.New(apperr.Invalid, "", "driver_id is a UUID")
	}
	net := func(date string) (int64, error) {
		var n int64
		for _, a := range []string{payable, receivable} {
			b, err := s.balancesAsOf(ctx, date, a)
			if err != nil {
				return 0, err
			}
			n -= b[a] // debit-positive: a credit raises what the driver is owed, a debit lowers it
		}
		return n, nil
	}
	var st DriverStatement
	var err error
	if st.Opening, err = net(f.AddDate(0, 0, -1).Format(time.DateOnly)); err != nil {
		return st, err
	}
	if st.Closing, err = net(to); err != nil {
		return st, err
	}
	rows, err := s.Pool.Query(ctx, `SELECT e.line_kind, sum(CASE e.direction WHEN 'C' THEN e.amount_minor ELSE -e.amount_minor END)
		FROM ledger_entries e JOIN journal_transactions j ON j.id = e.txn_id JOIN accounts a ON a.id = e.account_id
		WHERE a.code IN ($1, $2) AND j.accounting_date BETWEEN $3::date AND $4::date
		GROUP BY e.line_kind ORDER BY e.line_kind`, payable, receivable, from, to)
	if err != nil {
		return st, err
	}
	var kind string
	var amount int64
	if _, err := pgx.ForEachRow(rows, []any{&kind, &amount}, func() error {
		switch {
		case amount == 0:
		case kind == postings.KindPayout:
			st.PaidOut = -amount
		case kind == postings.KindPayoutReturn:
			st.Returned = amount
		case kind == postings.KindDebtPayment:
			st.DebtPaid = amount
		default:
			st.Earnings = append(st.Earnings, StatementLine{Kind: kind, Amount: amount})
		}
		return nil
	}); err != nil {
		return st, err
	}
	final, err := s.final(ctx, to)
	st.Provisional = !final
	return st, err
}
